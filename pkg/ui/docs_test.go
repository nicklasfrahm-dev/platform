package ui_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type docsPage struct {
	path       string
	wantStatus int
	contains   []string
}

// docsPages checks the pages of the API reference served at serverURL.
func docsPages(serverURL string) []docsPage {
	return []docsPage{
		{
			path:       "/docs/",
			wantStatus: http.StatusOK,
			contains: []string{
				"Up API", "Clusters", `href="/docs/operations/listClusters"`, serverURL,
				// The search palette holds every operation and schema.
				"data-docs-palette", `data-title="download the kubeconfig of a cluster"`, `data-title="clusterspec"`,
			},
		},
		{
			path:       "/docs/operations/createTask",
			wantStatus: http.StatusOK,
			contains: []string{
				`<code class="docs-path">/api/v1/tasks</code>`,
				// The samples are highlighted.
				`<span class="tok-keyword">curl</span> <span class="tok-flag">--request</span> POST`,
				`JSON.<span class="tok-function">stringify</span>`,
				`requests.<span class="tok-function">request</span>`,
				"http.MethodPost",
				`href="/docs/schemas/TaskSpec"`,
				`<span class="tok-key">&#34;apiVersion&#34;</span>`,
			},
		},
		{
			path:       "/docs/operations/getCluster",
			wantStatus: http.StatusOK,
			contains: []string{
				`hx-post="/docs/operations/getCluster/samples"`,
				`name="path.name"`,
				`data-docs-token`,
				`data-docs-tab="default-unauthorized">401</button>`,
				"authentication required",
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
}

func TestDocs(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	for _, testCase := range docsPages(server.URL) {
		t.Run(testCase.path, func(t *testing.T) {
			t.Parallel()

			status, body := send(t, server, http.MethodGet, testCase.path, nil)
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

// send returns the status and the body of a request, whatever the status.
// A form, if any, is sent as the body.
func send(t *testing.T, server *httptest.Server, method, path string, form url.Values) (int, string) {
	t.Helper()

	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}

	req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, body)
	if err != nil {
		t.Fatalf("NewRequest() error = %v", err)
	}

	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s error = %v", method, path, err)
	}

	defer func() { _ = res.Body.Close() }()

	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("failed to read body: %v", err)
	}

	return res.StatusCode, string(data)
}

func TestDocsSamples(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	tests := []struct {
		name       string
		id         string
		form       url.Values
		wantStatus int
		contains   []string
	}{
		{
			name:       "parameters",
			id:         "getFile",
			form:       url.Values{"query.path": {"charts/dex/Chart.yaml"}},
			wantStatus: http.StatusOK,
			contains:   []string{"/api/v1/configuration/files?path=charts%2Fdex%2FChart.yaml", `id="request-samples"`},
		},
		{
			name:       "body",
			id:         "createTask",
			form:       url.Values{"body": {`{"spec":{"type":"ChartUpgrade","application":"dex"}}`}},
			wantStatus: http.StatusOK,
			contains:   []string{`&#34;application&#34;: &#34;dex&#34;`},
		},
		{name: "unknown operation", id: "missing", form: url.Values{}, wantStatus: http.StatusNotFound},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			status, body := send(t, server, http.MethodPost, "/docs/operations/"+testCase.id+"/samples", testCase.form)
			if status != testCase.wantStatus {
				t.Errorf("status = %d, want %d", status, testCase.wantStatus)
			}

			for _, want := range testCase.contains {
				if !strings.Contains(body, want) {
					t.Errorf("body does not contain %q:\n%s", want, body)
				}
			}
		})
	}
}
