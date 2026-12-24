package cluster_test

import (
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/endoflife"
)

const (
	metaPath    = "clusters/prd-cph02/meta.yaml"
	diskPatch   = "clusters/prd-cph02/patches/10-role-cp-disk.yaml"
	odroidPatch = "clusters/prd-cph02/patches/20-pool-odroidc4.yaml"
	ciliumPatch = "clusters/prd-cph02/patches/10-role-cp-cilium.yaml"
	odroidImage = "ghcr.io/nicklasfrahm-dev/images/talos-installer/odroid-c4"
)

// kubernetesCycles are the Kubernetes releases of the upgrade tests, of which
// Talos 1.14 supports 1.32 to 1.37.
func kubernetesCycles() staticLifecycles {
	return staticLifecycles{cycles: []endoflife.Cycle{
		{Cycle: cycleLatest, Latest: "1.38.1"},
		{Cycle: cycleCompatible, Latest: "1.37.5"},
		{Cycle: "1.36", Latest: "1.36.4"},
		{Cycle: "1.35", Latest: "1.35.11"},
	}}
}

// newUpgradeService serves a cluster with config patches that pin installer
// images of its Talos version and an image that is no installer.
func newUpgradeService(kubernetes, talos string, tags ...string) *cluster.Service {
	bare := strings.TrimPrefix(talos, "v")

	return cluster.NewService(cluster.NewRepository(staticSource{files: fstest.MapFS{
		metaPath:  metaWithTalos(kubernetes, talos),
		diskPatch: {Data: []byte("installer:\n  image: factory.talos.dev/installer/abc:" + talos + "\n")},
		odroidPatch: {Data: []byte("installer:\n  # Self-built.\n" +
			"  image: " + odroidImage + ":" + bare + "\n")},
		ciliumPatch: {Data: []byte("image: alpine/kubectl:" + bare + "\n")},
	}}), kubernetesCycles(), staticReleases{tags: tags})
}

func TestPlanKubernetesUpgrade(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		version string
		want    string
		err     error
	}{
		{name: "next minor version", version: "v1.35.11", want: "v1.36.4"},
		{name: "one minor version at a time", version: "v1.36.3", want: kubernetesStepped},
		{name: "patch held back by talos", version: kubernetesPinned, want: kubernetesStepped},
		{name: "latest supported by talos", version: kubernetesStepped, err: cluster.ErrUpToDate},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			upgrade, err := newUpgradeService(testCase.version, talosPinned).
				PlanKubernetesUpgrade(t.Context(), "prd-cph02")
			if !errors.Is(err, testCase.err) {
				t.Fatalf("got error %v, want %v", err, testCase.err)
			}

			if testCase.err != nil {
				return
			}

			want := strings.Replace(string(metaWithTalos(testCase.version, talosPinned).Data),
				"kubernetesVersion: "+testCase.version, "kubernetesVersion: "+testCase.want, 1)

			if upgrade.To != testCase.want || upgrade.Revision != revision || len(upgrade.Files) != 1 ||
				string(upgrade.Files[metaPath]) != want {
				t.Fatalf("got upgrade to %s at %s with files %v, want %s with only the version changed",
					upgrade.To, upgrade.Revision, upgrade.Files, testCase.want)
			}
		})
	}
}

func TestPlanKubernetesUpgradeNotFound(t *testing.T) {
	t.Parallel()

	_, err := newUpgradeService("v1.36.3", talosPinned).PlanKubernetesUpgrade(t.Context(), "nope")
	if !errors.Is(err, cluster.ErrNotFound) {
		t.Fatalf("got %v, want %v", err, cluster.ErrNotFound)
	}
}

func TestPlanTalosUpgrade(t *testing.T) {
	t.Parallel()

	upgrade, err := newUpgradeService(kubernetesPinned, talosPinned, "v1.14.7", talosPatch, "v1.15.0-beta.0", talosLatest).
		PlanTalosUpgrade(t.Context(), "prd-cph02")
	if err != nil {
		t.Fatal(err)
	}

	files := map[string]string{
		metaPath:    "talosVersion: v1.14.9\n",
		diskPatch:   "image: factory.talos.dev/installer/abc:v1.14.9\n",
		odroidPatch: "  # Self-built.\n  image: " + odroidImage + ":1.14.9\n",
	}

	if upgrade.From != talosPinned || upgrade.To != talosPatch || len(upgrade.Files) != len(files) {
		t.Fatalf("got upgrade from %s to %s of %d files, want %s to v1.14.9 of %d",
			upgrade.From, upgrade.To, len(upgrade.Files), talosPinned, len(files))
	}

	for file, want := range files {
		if !strings.Contains(string(upgrade.Files[file]), want) {
			t.Errorf("%s does not contain %q:\n%s", file, want, upgrade.Files[file])
		}
	}

	checkImages(t, upgrade.Images)
}

// checkImages checks that a Talos upgrade tags the factory and the self-built
// installer, keeping the tag of the latter without a v.
func checkImages(t *testing.T, images []cluster.ImageUpgrade) {
	t.Helper()

	if len(images) != 2 || images[1].Repository != odroidImage || images[1].From != "1.14.7" ||
		images[1].To != strings.TrimPrefix(talosPatch, "v") {
		t.Fatalf("got images %+v, want the factory and the self-built installer", images)
	}
}

func TestPlanTalosUpgradeUnknown(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		kubernetes string
		talos      string
	}{
		// The compatibility matrix of the Talos library knows no upgrade to
		// talosUnknown.
		{name: "newer than the matrix", kubernetes: kubernetesPinned, talos: "v1.98.0"},
		// Talos 1.14 supports Kubernetes 1.32 and later.
		{name: "kubernetes too old", kubernetes: "v1.31.0", talos: "v1.13.4"},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			_, err := newUpgradeService(testCase.kubernetes, testCase.talos, "v1.13.4", talosPatch, talosLatest,
				talosUnknown).PlanTalosUpgrade(t.Context(), "prd-cph02")
			if !errors.Is(err, cluster.ErrUpToDate) {
				t.Fatalf("got %v, want %v", err, cluster.ErrUpToDate)
			}
		})
	}
}
