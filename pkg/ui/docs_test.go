package ui_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestDocs(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	tests := []struct {
		path       string
		wantStatus int
		contains   []string
	}{
		{
			path:       "/docs/",
			wantStatus: http.StatusOK,
			contains:   []string{"Up API", "Clusters", `href="/docs/operations/listClusters"`, server.URL},
		},
		{
			path:       "/docs/operations/createTask",
			wantStatus: http.StatusOK,
			contains: []string{
				`<code class="docs-path">/api/v1/tasks</code>`,
				"curl --request POST",
				"JSON.stringify",
				"requests.request",
				"http.MethodPost",
				`href="/docs/schemas/TaskSpec"`,
				`<span class="tok-key">&#34;apiVersion&#34;</span>`,
			},
		},
		{
			path:       "/docs/schemas/Cluster",
			wantStatus: http.StatusOK,
			contains:   []string{"ClusterSpec", "Example"},
		},
		{path: "/docs/operations/missing", wantStatus: http.StatusNotFound, contains: []string{"There is no such page"}},
		{path: "/docs/schemas/Missing", wantStatus: http.StatusNotFound},
		{path: "/docs/openapi.yaml", wantStatus: http.StatusOK, contains: []string{"openapi: 3.0.3", "x-displayName"}},
	}

	for _, testCase := range tests {
		t.Run(testCase.path, func(t *testing.T) {
			t.Parallel()

			status, body := fetch(t, server.URL+testCase.path)
			if status != testCase.wantStatus {
				t.Errorf("status = %d, want %d", status, testCase.wantStatus)
			}

			for _, want := range testCase.contains {
				if !strings.Contains(body, want) {
					t.Errorf("body does not contain %q", want)
				}
			}
		})
	}
}

// fetch returns the status and the body of a GET request, whatever the
// status.
func fetch(t *testing.T, url string) (int, string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("NewRequest() error = %v", err)
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s error = %v", url, err)
	}

	defer func() { _ = res.Body.Close() }()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("failed to read body: %v", err)
	}

	return res.StatusCode, string(body)
}
