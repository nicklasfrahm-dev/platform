package registry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// DeletionWorkflow is the workflow of the configuration repository that
	// deletes the versions of a package, see
	// .github/workflows/delete-package-versions.yaml. GitHub Apps cannot be
	// granted the admin access to packages that deleting versions requires,
	// while the token of a workflow of the repository can.
	DeletionWorkflow = "delete-package-versions.yaml"
	// deletionPoll is how often the run of a package is checked.
	deletionPoll = 10 * time.Second
	// deletionListed bounds how long a started run takes to be listed.
	deletionListed = 5 * time.Minute
	// statusCompleted is the status of a run that finished.
	statusCompleted = "completed"
)

// errNoDeletionRun is returned if the run of a package is not listed.
var errNoDeletionRun = errors.New("workflow run not found")

// workflowRun is a run of a workflow as GitHub lists it.
type workflowRun struct {
	DisplayTitle string `json:"display_title"` //nolint:tagliatelle // Defined by the GitHub API.
	Status       string `json:"status"`
	HTMLURL      string `json:"html_url"` //nolint:tagliatelle // Defined by the GitHub API.
}

// DeleteVersions starts the workflow that deletes the versions of a package
// with the IDs, in order, on the served branch of the configuration
// repository, as the cleanup called cleanup, unless it started already, so
// that a resumed cleanup does not start it twice. The workflow stops at the
// first version that it cannot delete.
func (r *Repository) DeleteVersions(ctx context.Context, cleanup, name string, ids []int64) error {
	actions, token, branch, err := r.deletionActions(ctx)
	if err != nil {
		return err
	}

	_, err = r.deletionRun(ctx, token, actions, cleanup, name)
	if err == nil || !errors.Is(err, errNoDeletionRun) {
		return err
	}

	versions := make([]string, 0, len(ids))
	for _, id := range ids {
		versions = append(versions, strconv.FormatInt(id, 10))
	}

	dispatch := map[string]any{
		"ref": branch,
		"inputs": map[string]string{
			"package":  name,
			"versions": strings.Join(versions, ","),
			"id":       cleanup,
		},
	}

	err = r.do(ctx, http.MethodPost, token, actions+"/workflows/"+DeletionWorkflow+"/dispatches", dispatch, nil)
	if err != nil {
		return fmt.Errorf("failed to start %s for %s: %w", DeletionWorkflow, name, err)
	}

	return nil
}

// AwaitDeletion waits until the run of the cleanup called cleanup that
// deletes versions of the package called name finished, and returns its web
// page. A run that is not listed in time fails.
func (r *Repository) AwaitDeletion(ctx context.Context, cleanup, name string) (string, error) {
	actions, token, _, err := r.deletionActions(ctx)
	if err != nil {
		return "", err
	}

	ticker := time.NewTicker(deletionPoll)
	defer ticker.Stop()

	deadline := time.Now().Add(deletionListed)

	for {
		run, err := r.deletionRun(ctx, token, actions, cleanup, name)

		done, err := deletionDone(run, err, time.Now().After(deadline))
		if done || err != nil {
			return run.HTMLURL, err
		}

		select {
		case <-ctx.Done():
			return "", ctx.Err() //nolint:wrapcheck // The cleanup resumes the wait.
		case <-ticker.C:
		}
	}
}

// deletionDone reports whether a run of the workflow that deletes versions
// finished, or why it cannot be awaited, given what listing it returned. A
// run that is not listed yet is awaited until late.
func deletionDone(run workflowRun, err error, late bool) (bool, error) {
	switch {
	case err == nil:
		return run.Status == statusCompleted, nil
	case errors.Is(err, errNoDeletionRun) && !late:
		return false, nil
	case errors.Is(err, errNoDeletionRun):
		return false, fmt.Errorf("%s did not start: %w", DeletionWorkflow, err)
	default:
		return false, err
	}
}

// VersionExists reports whether a version of a package of owner exists.
func (r *Repository) VersionExists(ctx context.Context, owner, name string, versionID int64) (bool, error) {
	token, err := r.tokens.Token(ctx)
	if err != nil {
		return false, fmt.Errorf("failed to get GitHub token: %w", err)
	}

	endpoint := "/orgs/" + url.PathEscape(owner) + "/packages/" + packageType + "/" + url.PathEscape(name) +
		"/versions/" + strconv.FormatInt(versionID, 10)

	err = r.get(ctx, token, endpoint, nil)
	if errors.Is(err, errMissing) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("failed to get version %d of %s: %w", versionID, name, err)
	}

	return true, nil
}

// deletionActions returns the endpoint of the actions of the configuration
// repository, a token and the served branch, which the workflow that deletes
// versions runs on.
func (r *Repository) deletionActions(ctx context.Context) (string, string, string, error) {
	snapshot, err := r.source.Snapshot(ctx)
	if err != nil {
		return "", "", "", fmt.Errorf("failed to get configuration: %w", err)
	}

	owner, repository, err := gitHubRepository(snapshot.Revision.Repository)
	if err != nil {
		return "", "", "", err
	}

	token, err := r.tokens.Token(ctx)
	if err != nil {
		return "", "", "", fmt.Errorf("failed to get GitHub token: %w", err)
	}

	actions := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repository) + "/actions"

	return actions, token, snapshot.Revision.Branch, nil
}

// deletionRun returns the run of the cleanup called cleanup that deletes
// versions of the package called name, among the latest runs of the workflow,
// by the name that the workflow gives it.
func (r *Repository) deletionRun(ctx context.Context, token, actions, cleanup, name string) (workflowRun, error) {
	var runs struct {
		WorkflowRuns []workflowRun `json:"workflow_runs"` //nolint:tagliatelle // Defined by the GitHub API.
	}

	err := r.get(ctx, token, actions+"/workflows/"+DeletionWorkflow+"/runs?event=workflow_dispatch&per_page=100", &runs)
	if err != nil {
		return workflowRun{}, fmt.Errorf("failed to list runs of %s: %w", DeletionWorkflow, err)
	}

	title := "Delete versions of " + name + " (" + cleanup + ")"

	for _, run := range runs.WorkflowRuns {
		if run.DisplayTitle == title {
			return run, nil
		}
	}

	return workflowRun{}, errNoDeletionRun
}
