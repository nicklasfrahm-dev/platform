package ui_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/auth"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/chart"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/machine"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/pubsub"
	"github.com/nicklasfrahm-dev/platform/pkg/ui"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/components"
)

const (
	dex         = "dex"
	charts      = "charts"
	readme      = "README.md"
	clusterName = "prd-cph02"
	dexVersion  = "1.2.0"
	dexLatest   = "1.3.0"
	appVersion  = "0.24.1"
	evError     = "error"
	// evServiceDetail holds the tabs of the service page.
	evServiceDetail = "service-detail"
	evRevision      = "revision"
	evArtifacts     = "artifacts"
	notFound        = "not found"
	location        = "cph02"
	dexRelease      = "deploy/clusters/prd-cph02/platform/dex.yml"
	evCluster       = "cluster"
	alpaca          = "alpaca"
	poolCP          = "controlplane"
	// instancesHidden marks the instances tab as inactive.
	instancesHidden = `data-tab-panel="instances" hidden`
	// nodesHidden marks the nodes tab as inactive.
	nodesHidden = `data-tab-panel="nodes" hidden`
	// dexStream is the event stream of the dex service.
	dexStream      = "/app/events/services/dex"
	overviewStream = "/app/events/overview"
	// instancesStream is the event stream of the instances tab of cph02.
	instancesStream = "/app/events/clusters/cph02?tab=instances"
	// registryStream is the event stream of the registry page.
	registryStream = "/app/events/registry"
	// evArtifact is the event of the detail page of an artifact.
	evArtifact = "artifact"
	// dexChartArtifact is the published dex chart.
	dexChartArtifact = "charts/dex"
	// upImageArtifact is the published image of up.
	upImageArtifact = "images/up"
	// dexReference is the reference of the published dex chart.
	dexReference = "ghcr.io/nicklasfrahm-dev/charts/dex"
)

var errNotFound = errors.New(notFound)

type fakeConfiguration struct {
	events *pubsub.Broker[configuration.Revision]
}

func (f fakeConfiguration) Snapshot(context.Context) (*configuration.Snapshot, error) {
	return &configuration.Snapshot{Revision: configuration.Revision{
		Repository:  "https://example.com/platform.git",
		Branch:      "main",
		Commit:      "0123456789abcdef",
		CommittedAt: time.Unix(0, 0),
		FetchedAt:   time.Unix(0, 0),
	}}, nil
}

func (f fakeConfiguration) Subscribe() (<-chan configuration.Revision, func()) {
	return f.events.Subscribe()
}

func (f fakeConfiguration) List(_ context.Context, dir string) (configuration.EntryList, error) {
	if dir == "missing" {
		return configuration.EntryList{}, errNotFound
	}

	return configuration.EntryList{Items: []configuration.Entry{
		{
			Metadata: meta.ObjectMeta{Name: charts},
			Spec:     configuration.EntrySpec{Path: charts, Type: configuration.Directory},
		},
		{
			Metadata: meta.ObjectMeta{Name: readme},
			Spec:     configuration.EntrySpec{Path: readme, Type: configuration.File},
			Status:   configuration.EntryStatus{Size: 3},
		},
	}}, nil
}

type fakeServices struct{}

func (fakeServices) List(ctx context.Context) (service.ServiceList, error) {
	svc, _ := fakeServices{}.Get(ctx, dex)

	return service.ServiceList{Items: []service.Resource{svc}}, nil
}

func (fakeServices) Get(_ context.Context, name string) (service.Resource, error) {
	if name != dex {
		return service.Resource{}, errNotFound
	}

	return service.Resource{
		Metadata: meta.Object(dex, "abc"),
		Spec:     service.ServiceSpec{ValueFiles: []string{"deploy/services/dex/00-base.yml"}},
		Status:   service.ServiceStatus{Instances: 1, Clusters: []string{clusterName}},
	}, nil
}

func (f fakeServices) AllInstances(ctx context.Context) (service.InstanceList, error) {
	return f.Instances(ctx, dex)
}

func (fakeServices) Instances(context.Context, string) (service.InstanceList, error) {
	return service.InstanceList{Items: []service.Instance{{
		Metadata: meta.ObjectMeta{Name: "prd-cph02.platform"},
		Spec: service.InstanceSpec{
			Service:     dex,
			Cluster:     clusterName,
			Tenant:      "platform",
			Chart:       service.ChartReference{Name: dex, Tag: dexVersion},
			ReleaseFile: dexRelease,
		},
		Status: service.InstanceStatus{
			Environment:     "prd",
			Location:        location,
			ValueFiles:      []string{dexRelease},
			LatestVersion:   dexLatest,
			UpdateAvailable: true,
		},
	}}}, nil
}

type fakeCharts struct{}

func (fakeCharts) List(ctx context.Context) (chart.ChartList, error) {
	c, _ := fakeCharts{}.Get(ctx, dex)

	return chart.ChartList{Items: []chart.Chart{c}}, nil
}

func (fakeCharts) Get(_ context.Context, name string) (chart.Chart, error) {
	if name != dex {
		return chart.Chart{}, errNotFound
	}

	return chart.Chart{
		Metadata: meta.ObjectMeta{Name: dex},
		Spec: chart.ChartSpec{
			Name:         dex,
			Version:      dexVersion,
			AppVersion:   appVersion,
			Type:         "application",
			Description:  "Dex.",
			Dependencies: []chart.Dependency{{Name: dex, Version: appVersion, Repository: "https://charts.dexidp.io"}},
		},
		Status: chart.ChartStatus{
			Path:    "charts/dex",
			Updates: 1,
			Dependencies: []chart.DependencyStatus{
				{Name: dex, Version: appVersion, LatestVersion: "0.25.0", UpdateAvailable: true},
			},
		},
	}, nil
}

type fakeClusters struct{}

func (fakeClusters) List(ctx context.Context) (cluster.ClusterList, error) {
	c, _ := fakeClusters{}.Get(ctx, location)

	return cluster.ClusterList{Items: []cluster.Cluster{c}}, nil
}

func (fakeClusters) Get(_ context.Context, name string) (cluster.Cluster, error) {
	if name != location {
		return cluster.Cluster{}, errNotFound
	}

	return cluster.Cluster{
		Metadata: meta.ObjectMeta{Name: location},
		Spec: cluster.ClusterSpec{
			Endpoint:          "https://cph02.example.com:6443",
			KubernetesVersion: "v1.37.3",
			TalosVersion:      "v1.14.7",
			Pools: []cluster.NodePool{{
				Name:  poolCP,
				Role:  cluster.Controlplane,
				Nodes: []cluster.Node{{Name: alpaca, Host: "10.0.20.1", Hostname: "alpaca.example.com"}},
			}},
		},
		Status: cluster.ClusterStatus{
			Nodes: 1,
			Talos: cluster.TalosStatus{State: cluster.TalosUpdateAvailable, LatestVersion: "v1.15.2"},
			Deployment: &cluster.Deployment{
				Name:        clusterName,
				Environment: "prd",
				Instances: []cluster.Instance{{
					Service:         dex,
					Tenant:          "platform",
					Chart:           cluster.ChartReference{Name: dex, Tag: dexVersion},
					ReleaseFile:     dexRelease,
					LatestVersion:   dexLatest,
					UpdateAvailable: true,
				}},
			},
			Kubernetes: cluster.Lifecycle{
				Phase:          cluster.Maintenance,
				Cycle:          "1.37",
				LatestPatch:    "1.37.5",
				PatchAvailable: true,
			},
		},
	}, nil
}

type fakeMachines struct{}

func (fakeMachines) List(ctx context.Context) (machine.MachineList, error) {
	m, _ := fakeMachines{}.Get(ctx, alpaca)

	return machine.MachineList{Items: []machine.Machine{m}}, nil
}

func (fakeMachines) Get(_ context.Context, name string) (machine.Machine, error) {
	if name != alpaca {
		return machine.Machine{}, fmt.Errorf("%w: %s", machine.ErrNotFound, name)
	}

	return machine.Machine{
		Metadata: meta.ObjectMeta{Name: alpaca},
		Spec: machine.MachineSpec{
			Hardware:   &machine.Hardware{Vendor: "Lenovo", Model: "M720q"},
			Interfaces: []machine.NetworkInterface{{Name: "enp1s0", MAC: "60:be:b4:19:ef:f4"}},
		},
		Status: machine.MachineStatus{
			File: "deploy/machines/alpaca.yaml",
			Nodes: []machine.NodeReference{{
				Cluster:  location,
				Pool:     poolCP,
				Role:     poolCP,
				Host:     "10.0.20.1",
				Hostname: "alpaca.example.com",
			}},
		},
	}, nil
}

// fakeArtifacts serves fixed artifacts. Its changes, if set, announce
// published versions.
type fakeArtifacts struct {
	changes *pubsub.Broker[struct{}]
}

func (f fakeArtifacts) Subscribe() (<-chan struct{}, func()) {
	if f.changes == nil {
		return nil, func() {}
	}

	return f.changes.Subscribe()
}

func (fakeArtifacts) List(context.Context) (registry.ArtifactList, error) {
	return registry.ArtifactList{Items: []registry.Artifact{{
		Metadata: meta.ObjectMeta{Name: dexChartArtifact},
		Spec:     registry.ArtifactSpec{Reference: dexReference},
		Status: registry.ArtifactStatus{
			Visibility: "public",
			URL:        "https://github.com/orgs/nicklasfrahm-dev/packages/container/package/charts%2Fdex",
			Versions:   []registry.ArtifactVersion{{Digest: "sha256:dex", Tags: []string{dexVersion}}},
		},
	}, {
		Metadata: meta.ObjectMeta{Name: upImageArtifact},
		Spec:     registry.ArtifactSpec{Reference: "ghcr.io/nicklasfrahm-dev/images/up"},
		Status:   registry.ArtifactStatus{Visibility: "public", LatestVersion: "0.132.0", LatestSize: 14 << 20},
	}}}, nil
}

func (f fakeArtifacts) Get(ctx context.Context, name string) (registry.Artifact, error) {
	list, _ := f.List(ctx)
	for _, artifact := range list.Items {
		if artifact.Metadata.Name == name {
			return artifact, nil
		}
	}

	return registry.Artifact{}, errNotFound
}

func (fakeArtifacts) Versions(_ context.Context, name string) (registry.ArtifactVersionList, error) {
	switch name {
	case dexChartArtifact:
		return registry.ArtifactVersionList{TotalSize: 3 << 10, Items: []registry.ArtifactVersion{
			{Digest: "sha256:aaaa", Tags: []string{"artifacthub.io"}},
			{Digest: "sha256:4f53cda18c2baa0c0354bb5f9a3ecbe5", Tags: []string{dexVersion, "latest"}, Size: 1536},
			{Digest: "sha256:0123456789abcdef", Tags: []string{"1.1.0"}},
		}}, nil
	case upImageArtifact:
		// No tag is a version, so none is hidden.
		return registry.ArtifactVersionList{Items: []registry.ArtifactVersion{
			{Digest: "sha256:bbbb", Tags: []string{"latest"}},
		}}, nil
	default:
		return registry.ArtifactVersionList{}, errNotFound
	}
}

func newTestServer(t *testing.T) (*httptest.Server, *pubsub.Broker[configuration.Revision]) {
	t.Helper()

	server, _, events := newTestRouterWithTasks(t, newFakeTasks())

	return server, events
}

func newTestServerWithTasks(
	t *testing.T,
	tasks ui.TaskService,
) (*httptest.Server, *pubsub.Broker[configuration.Revision]) {
	t.Helper()

	server, _, events := newTestRouterWithTasks(t, tasks)

	return server, events
}

func newTestRouter(t *testing.T) (*httptest.Server, *ui.Router, *pubsub.Broker[configuration.Revision]) {
	t.Helper()

	return newTestRouterWithTasks(t, newFakeTasks())
}

func newTestRouterWithTasks(
	t *testing.T,
	tasks ui.TaskService,
) (*httptest.Server, *ui.Router, *pubsub.Broker[configuration.Revision]) {
	t.Helper()

	return newTestRouterWith(t, tasks, fakeArtifacts{})
}

func newTestRouterWith(
	t *testing.T,
	tasks ui.TaskService,
	artifacts ui.ArtifactService,
) (*httptest.Server, *ui.Router, *pubsub.Broker[configuration.Revision]) {
	t.Helper()

	events := pubsub.NewBroker[configuration.Revision]()
	router := ui.NewRouter(ui.Services{
		Configuration: fakeConfiguration{events: events},
		Services:      fakeServices{},
		Charts:        fakeCharts{},
		Clusters:      fakeClusters{},
		Machines:      fakeMachines{},
		Tasks:         tasks,
		Artifacts:     artifacts,
		Policies: registry.NewPolicies(newFakePolicyStore(), slog.New(slog.DiscardHandler),
			registry.WithPolicyPublisher(&recordingPublisher{}), registry.WithCleanup()),
		Secrets:  fakeSecrets{},
		Releases: fakeReleases{},
	}, slog.New(slog.DiscardHandler), time.Hour)

	mux := http.NewServeMux()
	router.Register(mux)

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return server, router, events
}

func TestPages(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	tests := []struct {
		path   string
		stream string
	}{
		{path: "/app/", stream: overviewStream},
		{path: "/app/services", stream: "/app/events/services"},
		{path: "/app/services/dex", stream: dexStream + "?tab="},
		{path: "/app/services/dex?tab=secrets", stream: dexStream + "?tab=secrets"},
		{path: "/app/clusters", stream: "/app/events/clusters"},
		{path: "/app/clusters/cph02", stream: "/app/events/clusters/cph02?tab="},
		{path: "/app/clusters/cph02?tab=instances", stream: instancesStream},
		{path: "/app/machines", stream: "/app/events/machines"},
		{path: "/app/machines/alpaca", stream: "/app/events/machines/alpaca"},
		{path: "/app/settings", stream: "/app/events/settings"},
		{path: "/app/charts", stream: "/app/events/charts"},
		{path: "/app/charts/dex", stream: "/app/events/charts/dex"},
		{path: "/app/registry", stream: registryStream + "?tab="},
		{path: "/app/registry?tab=cleanup-policies", stream: registryStream + "?tab=cleanup-policies"},
		{path: "/app/registry/charts/dex", stream: registryStream + "/charts/dex"},
		{path: "/app/registry/cleanup-policies/new", stream: "/app/events/registry/cleanup-policies"},
		{
			path:   "/app/registry/cleanup-policies/" + imagesPolicy,
			stream: "/app/events/registry/cleanup-policies/" + imagesPolicy,
		},
		{path: "/app/configuration/charts/", stream: "/app/events/configuration/charts/"},
		{path: "/app/tasks", stream: "/app/events/tasks"},
		{path: "/app/tasks/" + doneTask, stream: "/app/events/tasks/" + doneTask},
		{path: "/app/release-notes", stream: "/app/events/release-notes"},
	}

	for _, testCase := range tests {
		t.Run(testCase.path, func(t *testing.T) {
			t.Parallel()

			body := get(t, server.URL+testCase.path)
			if !strings.Contains(body, `sse-connect="`+testCase.stream+`"`) {
				t.Fatalf("page does not connect to %s:\n%s", testCase.stream, body)
			}

			// Streamed fragments are morphed into the page instead of replacing it.
			if !strings.Contains(body, `hx-ext="sse, morph" hx-swap="morph:innerHTML"`) {
				t.Fatal("page does not morph streamed fragments")
			}
		})
	}
}

func TestStatic(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	if body := get(t, server.URL+"/app/static/app.css"); !strings.Contains(body, ":root") {
		t.Fatal("stylesheet not served")
	}

	// The layout must reference the vendored scripts, which must be served.
	page := get(t, server.URL+"/app/")
	for _, script := range []string{
		"/app/static/vendor/htmx-2.0.4.min.js",
		"/app/static/vendor/htmx-ext-sse-2.2.4.js",
		"/app/static/vendor/idiomorph-ext-0.8.0.min.js",
	} {
		if !strings.Contains(page, `src="`+script+`"`) {
			t.Fatalf("layout does not load %s", script)
		}

		if get(t, server.URL+script) == "" {
			t.Fatalf("%s is empty", script)
		}
	}

	if !strings.Contains(page, `href="/app/static/favicon.png"`) {
		t.Fatal("layout does not link the favicon")
	}

	// The stylesheet must reference the vendored fonts, which must be served.
	css := get(t, server.URL+"/app/static/app.css")
	for _, font := range []string{
		"vendor/fonts/inter-5.1.1-latin-wght-normal.woff2",
		"vendor/fonts/jetbrains-mono-5.1.2-latin-wght-normal.woff2",
	} {
		if !strings.Contains(css, font) {
			t.Fatalf("stylesheet does not load %s", font)
		}

		// Fonts are preloaded so that they are ready before the first paint.
		if !strings.Contains(page, `<link rel="preload" href="/app/static/`+font+`"`) {
			t.Fatalf("layout does not preload %s", font)
		}

		if get(t, server.URL+"/app/static/"+font) == "" {
			t.Fatalf("%s is empty", font)
		}
	}
}

func TestStaticCaching(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	tests := []struct {
		path  string
		cache string
	}{
		{path: "/app/static/app.css", cache: "no-cache"},
		{path: "/app/static/vendor/htmx-2.0.4.min.js", cache: "public, max-age=31536000, immutable"},
	}

	for _, testCase := range tests {
		t.Run(testCase.path, func(t *testing.T) {
			t.Parallel()

			status, header := request(t, server.URL+testCase.path, "")
			etag := header.Get("ETag")

			if status != http.StatusOK || etag == "" || header.Get("Cache-Control") != testCase.cache {
				t.Fatalf("got %d with ETag %q and Cache-Control %q, want 200 with an ETag and %q",
					status, etag, header.Get("Cache-Control"), testCase.cache)
			}

			if status, _ := request(t, server.URL+testCase.path, etag); status != http.StatusNotModified {
				t.Fatalf("got %d for a cached copy, want %d", status, http.StatusNotModified)
			}
		})
	}
}

// request gets url, optionally only if it does not match the ETag, and
// returns the status and headers of the response.
func request(t *testing.T, url, etag string) (int, http.Header) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}

	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	return resp.StatusCode, resp.Header
}

func TestStreams(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	tests := []struct {
		path   string
		events []string
		want   string
	}{
		{path: overviewStream, events: []string{"overview"}, want: "0123456"},
		{path: overviewStream, events: []string{"overview"}, want: "Upgrade Talos of 1 node of cph02 to v1.15.2"},
		{path: "/app/events/services", events: []string{"services"}, want: `href="/app/clusters/cph02">prd-cph02`},
		{path: dexStream, events: []string{"service", evServiceDetail}, want: dexVersion},
		{path: "/app/events/services/nope", events: []string{evError}, want: notFound},
		{path: "/app/events/clusters", events: []string{"clusters"}, want: "Maintenance"},
		{path: "/app/events/clusters/cph02", events: []string{evCluster}, want: instancesHidden},
		{path: instancesStream, events: []string{evCluster}, want: nodesHidden},
		{path: "/app/events/clusters/cph02?tab=unknown", events: []string{evCluster}, want: instancesHidden},
		{path: "/app/events/clusters/nope", events: []string{evError}, want: notFound},
		{
			path:   "/app/events/clusters/cph02?tab=nodes",
			events: []string{evCluster},
			want:   `href="/app/machines/alpaca">alpaca`,
		},
		{path: "/app/events/machines", events: []string{"machines"}, want: "Lenovo M720q"},
		{path: "/app/events/machines/alpaca", events: []string{"machine"}, want: "60:be:b4:19:ef:f4"},
		{path: "/app/events/machines/nope", events: []string{evError}, want: notFound},
		{path: "/app/events/charts", events: []string{charts}, want: appVersion},
		{path: "/app/events/charts/dex", events: []string{"chart"}, want: "0.25.0"},
		{path: "/app/events/tasks", events: []string{"tasks"}, want: dexPullRequest},
		{path: "/app/events/tasks/" + doneTask, events: []string{"task", "title"}, want: dexPullRequest},
		{path: "/app/events/tasks/nope", events: []string{evError}, want: notFound},
		{path: registryStream, events: []string{evArtifacts}, want: dexReference},
		{path: "/app/events/configuration/", events: []string{"entries"}, want: readme},
		{path: "/app/events/configuration/missing", events: []string{evError}, want: notFound},
	}

	for _, testCase := range tests {
		t.Run(testCase.path, func(t *testing.T) {
			t.Parallel()

			stream := openStream(t, server.URL+testCase.path)

			// Successful renders clear the error area; every stream ends
			// with the revision shown in the header.
			want := testCase.events
			if want[0] != evError {
				want = append(want, evError)
			}

			want = append(want, evRevision)

			names, data := stream.next(t, len(want))
			if strings.Join(names, ",") != strings.Join(want, ",") {
				t.Fatalf("got events %v, want %v", names, want)
			}

			if !strings.Contains(data, testCase.want) {
				t.Fatalf("events do not contain %q:\n%s", testCase.want, data)
			}
		})
	}
}

func TestRegistryIcons(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	// Charts and container images are told apart by their icons.
	_, data := openStream(t, server.URL+registryStream).next(t, 1)
	for _, want := range []string{"lucide-helm", "lucide-container"} {
		if !strings.Contains(data, want) {
			t.Fatalf("artifacts do not contain %q:\n%s", want, data)
		}
	}
}

func TestArtifactDetail(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	tests := []struct {
		path   string
		event  string
		want   []string
		absent []string
	}{
		{
			// Rows link to the detail pages of artifacts.
			path:  registryStream,
			event: evArtifacts,
			want:  []string{`href="/app/registry/charts/dex"`, "14.0 MiB"},
		},
		{
			// All tags with their size and a short digest. Unknown sizes are
			// shown as such.
			path:  registryStream + "/charts/dex",
			event: evArtifact,
			want:  []string{"1.1.0", "1.5 KiB", "unknown", "sha256:4f53cda18c2b<", dexReference, "3.0 KiB"},
		},
		{
			// Tags that are not versions are hidden until they are shown:
			// a version with only such tags and the tags next to versions.
			path:  registryStream + "/charts/dex",
			event: evArtifact,
			want: []string{
				"Show 2 hidden tags",
				`<tr data-hidden-tag>`,
				`<span data-hidden-tag><span class="chip">latest`,
			},
		},
		{
			path:   registryStream + "/images/up",
			event:  evArtifact,
			want:   []string{`<span class="chip">latest`},
			absent: []string{"data-hidden-tag>", "hidden tag"},
		},
		{path: registryStream + "/charts/nope", event: evError, want: []string{notFound}},
	}

	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			t.Parallel()

			names, data := openStream(t, server.URL+test.path).next(t, 1)
			if names[0] != test.event {
				t.Fatalf("got events %v, want %s", names, test.event)
			}

			for _, want := range test.want {
				if !strings.Contains(data, want) {
					t.Fatalf("events do not contain %q:\n%s", want, data)
				}
			}

			for _, absent := range test.absent {
				if strings.Contains(data, absent) {
					t.Fatalf("events contain %q:\n%s", absent, data)
				}
			}
		})
	}
}

func TestRegistryUnconfigured(t *testing.T) {
	t.Parallel()

	router := ui.NewRouter(ui.Services{
		Configuration: fakeConfiguration{events: pubsub.NewBroker[configuration.Revision]()},
		Artifacts:     registry.Unconfigured{},
	}, slog.New(slog.DiscardHandler), time.Hour)

	mux := http.NewServeMux()
	router.Register(mux)

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	names, data := openStream(t, server.URL+registryStream).next(t, 2)
	if names[0] != evError || !strings.Contains(data, "GitHub App") {
		t.Fatalf("got events %v, want an error explaining the GitHub App:\n%s", names, data)
	}
}

func TestStreamRendersNewRevisions(t *testing.T) {
	t.Parallel()

	server, events := newTestServer(t)
	stream := openStream(t, server.URL+"/app/events/charts")

	stream.next(t, 3)
	events.Publish(configuration.Revision{Commit: "def"})

	names, _ := stream.next(t, 3)
	if names[0] != charts {
		t.Fatalf("got events %v after a new revision, want charts first", names)
	}
}

func TestRegistryStreamRendersPublishedArtifacts(t *testing.T) {
	t.Parallel()

	artifacts := fakeArtifacts{changes: pubsub.NewBroker[struct{}]()}
	server, _, _ := newTestRouterWith(t, newFakeTasks(), artifacts)
	stream := openStream(t, server.URL+"/app/events/registry")

	stream.next(t, 3)

	// The heartbeat of the test router is an hour, so only the publication
	// can render the artifacts again.
	artifacts.changes.Publish(struct{}{})

	names, _ := stream.next(t, 3)
	if names[0] != evArtifacts {
		t.Fatalf("got events %v after a version was published, want artifacts first", names)
	}
}

func TestStreamRendersOnlyChanges(t *testing.T) {
	t.Parallel()

	caches := pubsub.NewBroker[struct{}]()
	router := ui.NewRouter(ui.Services{
		Configuration: fakeConfiguration{events: pubsub.NewBroker[configuration.Revision]()},
		Services:      fakeServices{},
		Charts:        fakeCharts{},
		Clusters:      fakeClusters{},
		Machines:      fakeMachines{},
		Tasks:         newFakeTasks(),
		Artifacts:     fakeArtifacts{},
		Secrets:       fakeSecrets{},
		Caches:        caches,
	}, slog.New(slog.DiscardHandler), time.Millisecond)

	mux := http.NewServeMux()
	router.Register(mux)

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	// Tasks change on GitHub, yet heartbeats only keep the connection alive
	// instead of rendering them again.
	tasks := openStream(t, server.URL+"/app/events/tasks")
	tasks.next(t, 3)
	tasks.heartbeats(t, 3)

	stream := openStream(t, server.URL+"/app/events/charts")
	stream.next(t, 3)
	stream.heartbeats(t, 3)

	caches.Publish(struct{}{})

	names, _ := stream.next(t, 3)
	if names[0] != charts {
		t.Fatalf("got events %v after a refresh, want charts first", names)
	}
}

func TestStreamEndsOnClose(t *testing.T) {
	t.Parallel()

	server, router, _ := newTestRouter(t)
	stream := openStream(t, server.URL+"/app/events/charts")

	stream.next(t, 3)
	router.Close()

	// The stream ends instead of waiting for the client to disconnect.
	for stream.scanner.Scan() {
	}

	err := stream.scanner.Err()
	if err != nil {
		t.Fatalf("got error %v, want the stream to end", err)
	}
}

func get(t *testing.T, url string) string {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("got status %d for %s", resp.StatusCode, url)
	}

	return string(body)
}

// eventStream reads server-sent events from a response.
type eventStream struct {
	scanner *bufio.Scanner
}

func openStream(t *testing.T, url string) *eventStream {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = resp.Body.Close() })

	if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("got content type %q", got)
	}

	return &eventStream{scanner: bufio.NewScanner(resp.Body)}
}

// next reads count events and returns their names and concatenated data.
func (s *eventStream) next(t *testing.T, count int) ([]string, string) {
	t.Helper()

	names := make([]string, 0, count)

	var data strings.Builder

	// An event is complete once the blank line terminating it was read.
	pending := ""

	for len(names) < count && s.scanner.Scan() {
		line := s.scanner.Text()

		switch {
		case strings.HasPrefix(line, "event: "):
			pending = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data:"):
			data.WriteString(strings.TrimPrefix(line, "data:"))
		case line == "" && pending != "":
			names = append(names, pending)
			pending = ""
		}
	}

	if len(names) < count {
		t.Fatalf("got %d events, want %d: %v", len(names), count, s.scanner.Err())
	}

	return names, data.String()
}

// heartbeats reads count heartbeats and fails if an event arrives first.
func (s *eventStream) heartbeats(t *testing.T, count int) {
	t.Helper()

	read := 0

	for read < count && s.scanner.Scan() {
		line := s.scanner.Text()

		switch {
		case strings.HasPrefix(line, "event: "):
			t.Fatalf("got %q, want only heartbeats", line)
		case strings.HasPrefix(line, ":"):
			read++
		}
	}

	if read < count {
		t.Fatalf("got %d heartbeats, want %d: %v", read, count, s.scanner.Err())
	}
}

func TestBreadcrumbs(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	tests := []struct {
		path string
		want []string
	}{
		{path: "/app/services", want: []string{`href="/app/">platform</a>`, `aria-current="page">services</span>`}},
		{path: "/app/services/dex", want: []string{
			`href="/app/">platform</a>`,
			`href="/app/services">services</a>`,
			`aria-current="page">dex</span>`,
		}},
		{path: "/app/clusters/cph02", want: []string{
			`href="/app/clusters">clusters</a>`,
			`aria-current="page">cph02</span>`,
		}},
	}

	for _, testCase := range tests {
		t.Run(testCase.path, func(t *testing.T) {
			t.Parallel()

			body := get(t, server.URL+testCase.path)
			for _, want := range testCase.want {
				if !strings.Contains(body, want) {
					t.Errorf("breadcrumbs do not contain %s", want)
				}
			}
		})
	}
}

func TestLandingReasons(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	tests := []struct {
		reason string
		alert  string
	}{
		{reason: "", alert: ""},
		{reason: auth.ReasonFailed, alert: "did not sign you in"},
		{reason: auth.ReasonDenied, alert: "not a member of a group"},
		{reason: "<script>", alert: ""},
	}

	for _, testCase := range tests {
		t.Run(testCase.reason, func(t *testing.T) {
			t.Parallel()

			body := get(t, server.URL+auth.HomePath+"?"+url.Values{auth.ReasonParam: {testCase.reason}}.Encode())
			if !strings.Contains(body, `href="`+auth.LoginPath+`"`) {
				t.Fatalf("landing page does not offer to sign in:\n%s", body)
			}

			if hasAlert := strings.Contains(body, `role="alert"`); hasAlert != (testCase.alert != "") ||
				!strings.Contains(body, testCase.alert) {
				t.Fatalf("got alert %t, want %q:\n%s", hasAlert, testCase.alert, body)
			}
		})
	}
}

func TestAccount(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	if body := get(t, server.URL+"/app/"); strings.Contains(body, `class="account"`) {
		t.Fatal("account shown without authentication")
	}

	var buf strings.Builder

	ctx := auth.WithIdentity(t.Context(), auth.Identity{Name: "octocat", Email: "octocat@example.com"})

	err := components.Account().Render(ctx, &buf)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"octocat@example.com", `action="` + auth.LogoutPath + `"`, `method="post"`} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("account does not contain %s:\n%s", want, buf.String())
		}
	}
}

func TestLanding(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	body := get(t, server.URL+"/")
	for _, want := range []string{"control plane", `href="` + auth.LoginPath + `"`, "Machines"} {
		if !strings.Contains(body, want) {
			t.Fatalf("landing page does not contain %s:\n%s", want, body)
		}
	}

	mux := http.NewServeMux()
	ui.NewRouter(ui.Services{}, slog.New(slog.DiscardHandler), time.Hour).Register(mux)

	req := httptest.NewRequestWithContext(auth.WithIdentity(t.Context(), auth.Identity{Name: "octocat"}),
		http.MethodGet, "/", nil)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusFound || recorder.Header().Get("Location") != "/app/" {
		t.Fatalf("got %d to %q, want signed in users sent to the overview", recorder.Code, recorder.Header().Get("Location"))
	}
}
