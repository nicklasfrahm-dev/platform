package cluster_test

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/endoflife"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

const (
	talosPinned = "v1.14.7"
	talosLatest = "v1.15.2"
	// talosUnknown is a Talos release that the compatibility matrix of the
	// Talos library does not know, as it is newer than all of them.
	talosUnknown = "v1.99.0"
	// kubernetesLatest is the latest Kubernetes release and
	// kubernetesCompatible the latest one that talosPinned supports.
	kubernetesLatest     = "1.38.1"
	kubernetesCompatible = "1.37.5"
	// kubernetesPinned is the Kubernetes version that most test clusters
	// pin and kubernetesStepped the release they upgrade to.
	kubernetesPinned  = "v1.37.3"
	kubernetesStepped = "v1.37.5"
	// cycleLatest is the latest Kubernetes cycle and cycleCompatible the
	// latest one that talosPinned supports.
	cycleLatest     = "1.38"
	cycleCompatible = "1.37"
	// talosPatch is the latest patch of the minor version of talosPinned.
	talosPatch = "v1.14.9"
	cilium     = "cilium"
)

var errUnavailable = errors.New("unavailable")

// revision is the commit of the test configuration.
const revision = "abc"

// checkType fails if a resource or list has an unexpected type or version.
func checkType(t *testing.T, apiVersion, kind, resourceVersion, wantKind string) {
	t.Helper()

	if apiVersion != meta.APIVersion || kind != wantKind || resourceVersion != revision {
		t.Fatalf("got %s %s at %q, want %s %s at %q",
			apiVersion, kind, resourceVersion, meta.APIVersion, wantKind, revision)
	}
}

type staticSource struct {
	files fstest.MapFS
}

func (s staticSource) Snapshot(context.Context) (*configuration.Snapshot, error) {
	return &configuration.Snapshot{FS: s.files, Revision: configuration.Revision{Commit: revision}}, nil
}

type staticLifecycles struct {
	cycles []endoflife.Cycle
	err    error
}

func (s staticLifecycles) Cycles(context.Context, string) ([]endoflife.Cycle, error) {
	return s.cycles, s.err
}

type staticReleases struct {
	tags []string
	err  error
}

func (s staticReleases) Versions(context.Context, string) ([]string, error) {
	return s.tags, s.err
}

func day(value string) endoflife.Milestone {
	date, _ := time.Parse(time.DateOnly, value)

	return endoflife.Milestone{Date: date}
}

func metaYAML(version string) *fstest.MapFile {
	return metaWithTalos(version, talosPinned)
}

func metaWithTalos(version, talos string) *fstest.MapFile {
	return &fstest.MapFile{Data: []byte(`name: prd-cph02
endpoint: https://cph02.example.com:6443
domain: example.com
kubernetesVersion: ` + version + `
talosVersion: ` + talos + `
pools:
  - name: controlplane
    role: controlplane
    nodes:
      - name: alpaca
        host: 10.0.20.1
  - name: pi4
    role: worker
    nodes:
      - name: fox
        host: 10.0.20.6
      - name: genet
        host: 10.0.20.7
`)}
}

func newService(version string, lifecycles cluster.LifecycleSource) *cluster.Service {
	return newServiceWith(metaYAML(version), lifecycles, staticReleases{tags: []string{talosPinned}})
}

func newServiceWith(
	file *fstest.MapFile,
	lifecycles cluster.LifecycleSource,
	releases cluster.ReleaseSource,
) *cluster.Service {
	release := func(chart string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte("chart:\n  name: " + chart + "\n  tag: 1.0.0\n")}
	}

	svc := cluster.NewService(cluster.NewRepository(staticSource{files: fstest.MapFS{
		"clusters/prd-cph02/meta.yaml":                     file,
		"clusters/prd-cph02/README.md":                     {Data: []byte("ignored")},
		"clusters/empty/README.md":                         {Data: []byte("no meta.yaml")},
		"deploy/clusters/prd-cph02/platform/dex.yml":       release("dex"),
		"deploy/clusters/prd-cph02/kube-system/cilium.yml": release(cilium),
		"deploy/clusters/stg-hel01/platform/dex.yml":       release("dex"),
		"charts/cilium/Chart.yaml":                         {Data: []byte("name: cilium\nversion: 1.1.0\n")},
		"charts/dex/Chart.yaml":                            {Data: []byte("name: dex\nversion: 1.0.0\n")},
	}}), lifecycles, releases)
	cluster.SetClock(svc, func() time.Time { return time.Date(2027, 5, 1, 0, 0, 0, 0, time.UTC) })

	return svc
}

func TestServiceGet(t *testing.T) {
	t.Parallel()

	got, err := newService(kubernetesPinned, staticLifecycles{}).Get(t.Context(), "prd-cph02")
	if err != nil {
		t.Fatal(err)
	}

	checkType(t, got.APIVersion, got.Kind, got.Metadata.ResourceVersion, cluster.KindCluster)

	if got.Status.Nodes != 3 || len(got.Spec.Pools) != 2 || got.Metadata.Name != "prd-cph02" {
		t.Fatalf("unexpected cluster: %+v", got)
	}

	worker := got.Spec.Pools[1]
	if worker.Role != cluster.Worker || worker.Nodes[0].Hostname != "fox.srv.example.com" {
		t.Fatalf("unexpected pool: %+v", worker)
	}

	_, err = newService(kubernetesPinned, staticLifecycles{}).Get(t.Context(), "empty")
	if !errors.Is(err, cluster.ErrNotFound) {
		t.Fatalf("got error %v, want %v", err, cluster.ErrNotFound)
	}
}

func TestServiceLifecycle(t *testing.T) {
	t.Parallel()

	cycles := []endoflife.Cycle{
		{Cycle: cycleLatest, Support: day("2027-12-28"), EOL: day("2028-02-28"), Latest: kubernetesLatest},
		{Cycle: cycleCompatible, Support: day("2027-08-28"), EOL: day("2027-10-28"), Latest: kubernetesCompatible},
		{Cycle: "1.36", Support: day("2027-04-28"), EOL: day("2027-06-28"), Latest: "1.36.3"},
		{Cycle: "1.35", Support: day("2026-12-28"), EOL: day("2027-02-28"), Latest: "1.35.11"},
	}

	known := staticLifecycles{cycles: cycles}
	unavailable := staticLifecycles{err: errUnavailable}

	tests := []struct {
		name    string
		version string
		source  staticLifecycles
		phase   cluster.LifecyclePhase
		patch   bool
		latest  string
	}{
		{
			name: "supported with patch", version: kubernetesPinned, source: known,
			phase: cluster.Supported, patch: true, latest: kubernetesLatest,
		},
		{name: "maintenance", version: "1.36.3", source: known, phase: cluster.Maintenance, latest: kubernetesLatest},
		{name: "unsupported", version: "v1.35.11", source: known, phase: cluster.Unsupported, latest: kubernetesLatest},
		{name: "unknown cycle", version: "v1.20.0", source: known, phase: cluster.Unknown, latest: kubernetesLatest},
		{name: "not pinned", version: `""`, source: known, phase: cluster.Unknown},
		{name: "invalid", version: "latest", source: known, phase: cluster.Unknown},
		{name: "source unavailable", version: kubernetesPinned, source: unavailable, phase: cluster.Unknown},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			list, err := newService(testCase.version, testCase.source).List(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			checkType(t, list.APIVersion, list.Kind, list.Metadata.ResourceVersion, cluster.KindClusterList)

			if len(list.Items) != 1 {
				t.Fatalf("got %d clusters, want 1", len(list.Items))
			}

			lifecycle := list.Items[0].Status.Kubernetes
			if lifecycle.Phase != testCase.phase || lifecycle.PatchAvailable != testCase.patch ||
				lifecycle.LatestVersion != testCase.latest {
				t.Fatalf("got %+v, want phase %s, patch %t and latest version %q",
					lifecycle, testCase.phase, testCase.patch, testCase.latest)
			}

			if lifecycle.Phase == cluster.Unknown && lifecycle.Message == "" {
				t.Fatal("unknown phase without a message")
			}
		})
	}
}

func TestServiceKubernetesCompatibility(t *testing.T) {
	t.Parallel()

	cycles := staticLifecycles{cycles: []endoflife.Cycle{
		{Cycle: cycleLatest, Latest: kubernetesLatest},
		{Cycle: cycleCompatible, Latest: kubernetesCompatible},
		{Cycle: "1.31", Latest: "1.31.14"},
	}}

	tests := []struct {
		name  string
		talos string
		want  string
	}{
		// Talos 1.14 supports Kubernetes 1.32 to 1.37.
		{name: "latest supported release", talos: talosPinned, want: kubernetesCompatible},
		{name: "talos newer than the matrix", talos: talosUnknown},
		{name: "talos not pinned", talos: `""`},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			svc := newServiceWith(metaWithTalos(kubernetesPinned, testCase.talos), cycles, staticReleases{})

			got, err := svc.Get(t.Context(), "prd-cph02")
			if err != nil {
				t.Fatal(err)
			}

			lifecycle := got.Status.Kubernetes
			if lifecycle.CompatibleVersion != testCase.want || lifecycle.LatestVersion != kubernetesLatest {
				t.Fatalf("got compatible version %q and latest version %q, want %q and %s",
					lifecycle.CompatibleVersion, lifecycle.LatestVersion, testCase.want, kubernetesLatest)
			}
		})
	}
}

func TestServiceDeployment(t *testing.T) {
	t.Parallel()

	got, err := newService(kubernetesPinned, staticLifecycles{}).Get(t.Context(), "prd-cph02")
	if err != nil {
		t.Fatal(err)
	}

	deployment := got.Status.Deployment
	if deployment == nil || deployment.Name != "prd-cph02" || deployment.Environment != "prd" {
		t.Fatalf("unexpected deployment: %+v", deployment)
	}

	// Instances are sorted by tenant and service.
	if len(deployment.Instances) != 2 || deployment.Instances[0].Service != cilium ||
		deployment.Instances[0].Tenant != "kube-system" || deployment.Instances[0].Chart.Name != cilium {
		t.Fatalf("unexpected instances: %+v", deployment.Instances)
	}
}

func TestServiceInstanceUpdates(t *testing.T) {
	t.Parallel()

	got, err := newService(kubernetesPinned, staticLifecycles{}).Get(t.Context(), "prd-cph02")
	if err != nil {
		t.Fatal(err)
	}

	// Instances are compared with the version of their chart in charts/.
	tests := []struct {
		service string
		latest  string
		update  bool
	}{
		{service: cilium, latest: "1.1.0", update: true},
		{service: "dex", latest: "1.0.0", update: false},
	}

	instances := got.Status.Deployment.Instances
	if len(instances) != len(tests) {
		t.Fatalf("got %d instances, want %d", len(instances), len(tests))
	}

	for index, testCase := range tests {
		instance := instances[index]
		if instance.Service != testCase.service || instance.LatestVersion != testCase.latest ||
			instance.UpdateAvailable != testCase.update {
			t.Errorf("got %s with update %t to %q, want %s with update %t to %q",
				instance.Service, instance.UpdateAvailable, instance.LatestVersion,
				testCase.service, testCase.update, testCase.latest)
		}
	}
}

func TestServiceTalos(t *testing.T) {
	t.Parallel()

	tags := []string{"v1.13.7", talosPinned, talosPatch, talosLatest, "v1.16.0-alpha.1", "pkg/v1.99.0"}
	known := staticReleases{tags: tags}

	tests := []struct {
		name     string
		pinned   string
		releases staticReleases
		state    cluster.TalosState
		latest   string
		patch    string
	}{
		{name: "update available", pinned: talosPinned, releases: known,
			state: cluster.TalosUpdateAvailable, latest: talosLatest, patch: talosPatch},
		{name: "up to date", pinned: talosLatest, releases: known,
			state: cluster.TalosUpToDate, latest: talosLatest, patch: talosLatest},
		{name: "not pinned", pinned: `""`, releases: known, state: cluster.TalosUnknown},
		{name: "invalid", pinned: "latest", releases: known, state: cluster.TalosUnknown},
		{
			name: "unavailable", pinned: talosPinned,
			releases: staticReleases{err: errUnavailable}, state: cluster.TalosUnknown,
		},
		{name: "no releases", pinned: talosPinned, releases: staticReleases{}, state: cluster.TalosUnknown},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			svc := newServiceWith(metaWithTalos(kubernetesPinned, testCase.pinned), staticLifecycles{}, testCase.releases)

			got, err := svc.Get(t.Context(), "prd-cph02")
			if err != nil {
				t.Fatal(err)
			}

			talos := got.Status.Talos
			if talos.State != testCase.state || talos.LatestVersion != testCase.latest || talos.LatestPatch != testCase.patch {
				t.Fatalf("got %+v, want state %s, latest %q and patch %q",
					talos, testCase.state, testCase.latest, testCase.patch)
			}

			if talos.State == cluster.TalosUnknown && talos.Message == "" {
				t.Fatal("unknown state without a message")
			}
		})
	}
}
