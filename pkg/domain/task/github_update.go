package task

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// rebaseMutation rebases a pull request onto its base branch, unless its
// head moved in the meantime.
const rebaseMutation = `mutation($id: ID!, $head: GitObjectID!) {
  updatePullRequestBranch(input: {pullRequestId: $id, expectedHeadOid: $head, updateMethod: REBASE}) {
    clientMutationId
  }
}`

// openPull is an open pull request with what updating its branch needs.
type openPull struct {
	pullRequest

	NodeID string `json:"node_id"` //nolint:tagliatelle // Defined by the GitHub API.
	Head   struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

// UpdatePullRequests implements Store. Each open pull request with
// auto-merge that is behind the base branch is rebased onto it or, if that
// fails, such as because of conflicts, has the base branch merged into it.
// Pull requests that neither works for are labelled with LabelOutdated and
// returned, while the label is removed from all others.
func (g *GitHub) UpdatePullRequests(ctx context.Context) ([]PullRequest, error) {
	pulls, err := g.openPulls(ctx)
	if err != nil {
		return nil, err
	}

	var (
		outdated []PullRequest
		errs     []error
	)

	for _, pull := range pulls {
		updated, err := g.updatePullRequest(ctx, pull)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to update pull request %s: %w", pull.HTMLURL, err))

			continue
		}

		if !updated {
			outdated = append(outdated, toOpenPullRequest(pull))
		}
	}

	return outdated, errors.Join(errs...)
}

// UpdatePullRequest implements Store. It brings a single pull request up to
// date like UpdatePullRequests, reading it again, as it may have changed since
// auto-merge was enabled. Pull requests that are closed or target another
// branch are left alone and not outdated.
func (g *GitHub) UpdatePullRequest(ctx context.Context, number int) (bool, error) {
	var pull openPull

	err := g.do(ctx, http.MethodGet, g.repoPath("pulls", strconv.Itoa(number)), nil, &pull)
	if err != nil {
		return false, fmt.Errorf("failed to get pull request #%d: %w", number, err)
	}

	if pull.State != stateOpen || pull.Base.Ref != g.base {
		return true, nil
	}

	updated, err := g.updatePullRequest(ctx, pull)
	if err != nil {
		return false, fmt.Errorf("failed to update pull request %s: %w", pull.HTMLURL, err)
	}

	return updated, nil
}

// Outdated implements Store. It lists the open pull requests with
// auto-merge that are labelled with LabelOutdated and still behind the base
// branch, as those updated by hand are only unlabelled by the next update.
func (g *GitHub) Outdated(ctx context.Context) ([]PullRequest, error) {
	pulls, err := g.openPulls(ctx)
	if err != nil {
		return nil, err
	}

	var outdated []PullRequest

	for _, pull := range pulls {
		if pull.AutoMerge == nil || !pull.hasLabel(LabelOutdated) {
			continue
		}

		behind, err := g.behind(ctx, pull)
		if err != nil {
			return nil, err
		}

		if behind {
			outdated = append(outdated, toOpenPullRequest(pull))
		}
	}

	return outdated, nil
}

// updatePullRequest brings a pull request with auto-merge up to date with
// the base branch and reports false if it could not. Pull requests without
// auto-merge are left alone.
func (g *GitHub) updatePullRequest(ctx context.Context, pull openPull) (bool, error) {
	if pull.AutoMerge == nil {
		return true, g.unlabelOutdated(ctx, pull)
	}

	behind, err := g.behind(ctx, pull)
	if err != nil {
		return false, err
	}

	if behind {
		err = g.rebaseBranch(ctx, pull)
		if rejected(err) {
			err = g.mergeBase(ctx, pull)
		}

		if rejected(err) {
			return false, g.labelOutdated(ctx, pull)
		}

		if err != nil {
			return false, err
		}
	}

	return true, g.unlabelOutdated(ctx, pull)
}

// rejected reports whether GitHub refused to update a branch, such as
// because of conflicts, as opposed to failing to answer, which is retried.
func rejected(err error) bool {
	status := statusOf(err)

	return status != 0 && status < http.StatusInternalServerError
}

// behind reports whether the base branch has commits that the pull request
// does not.
func (g *GitHub) behind(ctx context.Context, pull openPull) (bool, error) {
	var comparison struct {
		BehindBy int `json:"behind_by"` //nolint:tagliatelle // Defined by the GitHub API.
	}

	err := g.do(ctx, http.MethodGet, g.repoPath("compare", g.base+"..."+pull.Head.SHA), nil, &comparison)
	if err != nil {
		return false, fmt.Errorf("failed to compare %s with %s: %w", pull.Head.Ref, g.base, err)
	}

	return comparison.BehindBy > 0, nil
}

// rebaseBranch rebases the branch of a pull request onto the base branch,
// which only the GraphQL API can.
func (g *GitHub) rebaseBranch(ctx context.Context, pull openPull) error {
	var result struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}

	err := g.send(ctx, http.MethodPost, g.graphqlURL, map[string]any{
		"query":     rebaseMutation,
		"variables": map[string]string{"id": pull.NodeID, "head": pull.Head.SHA},
	}, &result)
	if err != nil {
		return fmt.Errorf("failed to rebase %s: %w", pull.Head.Ref, err)
	}

	if len(result.Errors) > 0 {
		messages := make([]string, 0, len(result.Errors))
		for _, e := range result.Errors {
			messages = append(messages, e.Message)
		}

		return &apiError{
			status:  http.StatusUnprocessableEntity,
			message: fmt.Sprintf("%s: failed to rebase %s: %s", ErrGitHub, pull.Head.Ref, strings.Join(messages, "; ")),
		}
	}

	return nil
}

// mergeBase merges the base branch into the branch of a pull request.
func (g *GitHub) mergeBase(ctx context.Context, pull openPull) error {
	err := g.do(ctx, http.MethodPut, g.repoPath("pulls", strconv.Itoa(pull.Number), "update-branch"), map[string]string{
		"expected_head_sha": pull.Head.SHA,
	}, nil)
	if err != nil {
		return fmt.Errorf("failed to merge %s into %s: %w", g.base, pull.Head.Ref, err)
	}

	return nil
}

// labelOutdated labels a pull request with LabelOutdated, unless it is.
func (g *GitHub) labelOutdated(ctx context.Context, pull openPull) error {
	if pull.hasLabel(LabelOutdated) {
		return nil
	}

	err := g.do(ctx, http.MethodPost, g.repoPath("issues", strconv.Itoa(pull.Number), keyLabels), map[string][]string{
		keyLabels: {LabelOutdated},
	}, nil)
	if err != nil {
		return fmt.Errorf("failed to label pull request %s: %w", pull.HTMLURL, err)
	}

	return nil
}

// unlabelOutdated removes LabelOutdated from a pull request, if it has it.
func (g *GitHub) unlabelOutdated(ctx context.Context, pull openPull) error {
	if !pull.hasLabel(LabelOutdated) {
		return nil
	}

	err := g.do(ctx, http.MethodDelete,
		g.repoPath("issues", strconv.Itoa(pull.Number), keyLabels, url.PathEscape(LabelOutdated)), nil, nil)
	if err != nil && statusOf(err) != http.StatusNotFound {
		return fmt.Errorf("failed to unlabel pull request %s: %w", pull.HTMLURL, err)
	}

	return nil
}

// openPulls lists the most recent open pull requests of the base branch.
func (g *GitHub) openPulls(ctx context.Context) ([]openPull, error) {
	query := url.Values{
		keyState:   {stateOpen},
		"base":     {g.base},
		keyPerPage: {strconv.Itoa(listLimit)},
	}

	var pulls []openPull

	err := g.do(ctx, http.MethodGet, g.repoPath("pulls")+"?"+query.Encode(), nil, &pulls)
	if err != nil {
		return nil, fmt.Errorf("failed to list open pull requests: %w", err)
	}

	return pulls, nil
}

// toOpenPullRequest converts an open pull request with auto-merge.
func toOpenPullRequest(pull openPull) PullRequest {
	return PullRequest{
		Number:    pull.Number,
		Url:       pull.HTMLURL,
		Title:     pull.Title,
		Branch:    pull.Head.Ref,
		State:     PullRequestStateOpen,
		AutoMerge: true,
	}
}
