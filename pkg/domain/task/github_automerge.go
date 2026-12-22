package task

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// autoMergeMutation enables auto-merge on a pull request, which squash
// merges it once its required checks pass, as all pull requests are merged.
const autoMergeMutation = `mutation($id: ID!) {
  enablePullRequestAutoMerge(input: {pullRequestId: $id, mergeMethod: SQUASH}) {
    clientMutationId
  }
}`

// cleanStatus is part of the error GitHub refuses auto-merge on a pull
// request with that can already merge.
const cleanStatus = "clean status"

// EnableAutoMerge implements Store. GitHub refuses auto-merge on a pull
// request that can already merge, such as because its checks passed, which
// is squash merged instead.
func (g *GitHub) EnableAutoMerge(ctx context.Context, pullRequest PullRequest) error {
	var pull openPull

	err := g.do(ctx, http.MethodGet, g.repoPath("pulls", strconv.Itoa(pullRequest.Number)), nil, &pull)
	if err != nil {
		return fmt.Errorf("failed to get pull request %s: %w", pullRequest.Url, err)
	}

	var result struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}

	err = g.send(ctx, http.MethodPost, g.graphqlURL, map[string]any{
		"query":     autoMergeMutation,
		"variables": map[string]string{"id": pull.NodeID},
	}, &result)
	if err != nil {
		return fmt.Errorf("failed to enable auto-merge on pull request %s: %w", pullRequest.Url, err)
	}

	if len(result.Errors) == 0 {
		return nil
	}

	messages := make([]string, 0, len(result.Errors))
	for _, e := range result.Errors {
		messages = append(messages, e.Message)
	}

	message := strings.Join(messages, "; ")
	if strings.Contains(message, cleanStatus) {
		return g.merge(ctx, pull)
	}

	return &apiError{
		status:  http.StatusUnprocessableEntity,
		message: fmt.Sprintf("%s: failed to enable auto-merge on pull request %s: %s", ErrGitHub, pullRequest.Url, message),
	}
}

// merge squash merges a pull request, unless its head moved in the
// meantime.
func (g *GitHub) merge(ctx context.Context, pull openPull) error {
	err := g.do(ctx, http.MethodPut, g.repoPath("pulls", strconv.Itoa(pull.Number), "merge"), map[string]string{
		"merge_method": "squash",
		"sha":          pull.Head.SHA,
	}, nil)
	if err != nil {
		return fmt.Errorf("failed to merge pull request %s: %w", pull.HTMLURL, err)
	}

	return nil
}
