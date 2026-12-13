package ui_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/vulnerability"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/pubsub"
	"github.com/nicklasfrahm-dev/platform/pkg/ui"
)

const (
	upStream     = registryStream + "/images/up"
	amd64Digest  = "sha256:amd64"
	arm64Digest  = "sha256:arm64"
	nextToken    = "next-token"
	upVersionTag = "sha256:bbbb"
	testCVE      = "CVE-2025-1"
	filterAll    = "all"
	defaultCase  = "default"
)

// fakeScans scans the two platforms of the only version of images/up: amd64
// was scanned and has two pages of vulnerabilities, arm64 is pending.
type fakeScans struct {
	changes *pubsub.Broker[struct{}]

	mu      sync.Mutex
	tokens  []string
	filters []string
}

func newFakeScans() *fakeScans {
	return &fakeScans{changes: pubsub.NewBroker[struct{}]()}
}

func (f *fakeScans) Subscribe() (<-chan struct{}, func()) {
	return f.changes.Subscribe()
}

func (f *fakeScans) Scans(_ context.Context, name string) (vulnerability.ScanList, error) {
	if name != upImageArtifact {
		return vulnerability.ScanList{}, nil
	}

	scannedAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	return vulnerability.ScanList{Items: []vulnerability.Scan{
		{
			Metadata: meta.ObjectMeta{Name: amd64Digest},
			Spec: vulnerability.ScanSpec{
				Version: upVersionTag, Platform: "linux/amd64", Reference: "ghcr.io/x/images/up@" + amd64Digest,
			},
			Status: vulnerability.ScanStatus{
				ScannedAt: &scannedAt,
				Summary:   vulnerability.VulnerabilitySummary{Critical: 2, High: 1},
			},
		},
		{
			Metadata: meta.ObjectMeta{Name: arm64Digest},
			Spec: vulnerability.ScanSpec{
				Version: upVersionTag, Platform: "linux/arm64", Reference: "ghcr.io/x/images/up@" + arm64Digest,
			},
		},
	}}, nil
}

func (f *fakeScans) Vulnerabilities(
	_ context.Context,
	_, _ string,
	_ int,
	token string,
	fixed *bool,
) (vulnerability.VulnerabilityList, error) {
	filter := filterAll
	if fixed != nil {
		filter = strconv.FormatBool(*fixed)
	}

	f.mu.Lock()
	f.tokens = append(f.tokens, token)
	f.filters = append(f.filters, filter)
	f.mu.Unlock()

	// The vulnerability has a fix, so none is unfixed.
	if fixed != nil && !*fixed {
		return vulnerability.VulnerabilityList{}, nil
	}

	list := vulnerability.VulnerabilityList{Items: []vulnerability.Vulnerability{{
		ID:               testCVE,
		Severity:         vulnerability.Critical,
		Package:          "stdlib",
		InstalledVersion: "v1.24.1",
		Target:           "up",
		URL:              "https://avd.aquasec.com/nvd/cve-2025-1",
	}}}

	if token == "" {
		list.Metadata.Continue = nextToken
	}

	return list, nil
}

func (f *fakeScans) requestedFilters() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.filters...)
}

func (f *fakeScans) requestedTokens() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.tokens...)
}

func newTestServerWithScans(t *testing.T, scans ui.ScanService) *httptest.Server {
	t.Helper()

	router := ui.NewRouter(ui.Services{
		Configuration: fakeConfiguration{events: pubsub.NewBroker[configuration.Revision]()},
		Services:      fakeServices{},
		Charts:        fakeCharts{},
		Clusters:      fakeClusters{},
		Machines:      fakeMachines{},
		Tasks:         newFakeTasks(),
		Artifacts:     fakeArtifacts{},
		Scans:         scans,
		Secrets:       fakeSecrets{},
		Releases:      fakeReleases{},
	}, slog.New(slog.DiscardHandler), time.Hour)

	mux := http.NewServeMux()
	router.Register(mux)

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return server
}

// artifactScanCase is a request of the artifact page with what its events
// contain and do not contain.
type artifactScanCase struct {
	name   string
	query  string
	want   []string
	absent []string
}

// artifactScanCases are the requests of TestArtifactScans.
func artifactScanCases() []artifactScanCase {
	return []artifactScanCase{
		{
			// The worst platform is summarized per version, and the default
			// platform is selected.
			name: "default",
			want: []string{
				">Vulnerabilities<",
				"2 critical",
				testCVE,
				`href="/api/v1/artifacts/images%2Fup/scans/sha256:amd64/sbom"`,
				`download="up-amd64.cdx.json"`,
				"continue=" + nextToken,
				"Next page",
			},
			absent: []string{"First page"},
		},
		{
			name:   "pending platform",
			query:  "?tab=vulnerabilities&scan=" + arm64Digest,
			want:   []string{"Not scanned yet", `data-tab-panel="vulnerabilities"`},
			absent: []string{testCVE, "/sbom"},
		},
		{
			// The filters link the selected scan, and the other links keep
			// the selected filter.
			name:  "fixed filter",
			query: "?tab=vulnerabilities&scan=" + amd64Digest + "&fixed=true",
			want: []string{
				">All<", ">Unfixed<", `fixed=false&amp;scan=sha256%3Aamd64`,
				`continue=` + nextToken + `&amp;fixed=true`,
			},
		},
		{
			name:  "unfixed filter without vulnerabilities",
			query: "?tab=vulnerabilities&scan=" + amd64Digest + "&fixed=false",
			want:  []string{"No unfixed vulnerabilities"},
		},
		{
			name:  "next page",
			query: "?tab=vulnerabilities&scan=" + amd64Digest + "&continue=" + nextToken,
			want:  []string{testCVE, "First page"},
		},
	}
}

func TestArtifactScans(t *testing.T) {
	t.Parallel()

	tests := artifactScanCases()

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			server := newTestServerWithScans(t, newFakeScans())

			_, data := openStream(t, server.URL+upStream+test.query).next(t, 3)

			for _, want := range test.want {
				if !strings.Contains(data, want) {
					t.Errorf("events do not contain %q:\n%s", want, data)
				}
			}

			for _, absent := range test.absent {
				if strings.Contains(data, absent) {
					t.Errorf("events contain %q:\n%s", absent, data)
				}
			}
		})
	}
}

func TestArtifactScansPassFilter(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		query string
		want  string
	}{
		// Only the fixable vulnerabilities are shown by default.
		{name: defaultCase, query: "", want: strconv.FormatBool(true)},
		{name: filterAll, query: "&fixed=all", want: filterAll},
		{name: "unfixed", query: "&fixed=false", want: strconv.FormatBool(false)},
		{name: "fixable", query: "&fixed=true", want: strconv.FormatBool(true)},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			scans := newFakeScans()
			server := newTestServerWithScans(t, scans)

			_, data := openStream(t, server.URL+upStream+"?scan="+amd64Digest+test.query).next(t, 3)

			if filters := scans.requestedFilters(); len(filters) != 1 || filters[0] != test.want {
				t.Fatalf("Vulnerabilities() got filters %v, want [%s]", filters, test.want)
			}

			if test.name == defaultCase && !strings.Contains(data, `aria-current="true">Fixable<`) {
				t.Errorf("Fixable is not the selected filter by default:\n%s", data)
			}
		})
	}
}

func TestArtifactScansPassContinueToken(t *testing.T) {
	t.Parallel()

	scans := newFakeScans()
	server := newTestServerWithScans(t, scans)

	openStream(t, server.URL+upStream+"?scan="+amd64Digest+"&continue="+nextToken).next(t, 3)

	tokens := scans.requestedTokens()
	if len(tokens) != 1 || tokens[0] != nextToken {
		t.Fatalf("Vulnerabilities() got tokens %v, want [%s]", tokens, nextToken)
	}
}

func TestArtifactWithoutScans(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	_, data := openStream(t, server.URL+upStream).next(t, 3)
	if strings.Contains(data, "Vulnerabilities") {
		t.Fatalf("artifact shows vulnerabilities without scans:\n%s", data)
	}
}

func TestArtifactStreamRendersScans(t *testing.T) {
	t.Parallel()

	scans := newFakeScans()
	server := newTestServerWithScans(t, scans)
	stream := openStream(t, server.URL+upStream)

	stream.next(t, 3)

	// The heartbeat of the test router is an hour, so only the changed scans
	// can render the artifact again.
	scans.changes.Publish(struct{}{})

	names, _ := stream.next(t, 3)
	if names[0] != evArtifact {
		t.Fatalf("got events %v after scans changed, want artifact first", names)
	}
}
