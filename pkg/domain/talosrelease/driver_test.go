package talosrelease_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/talosrelease"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

// fakePlanner plans a fixed upgrade or fails.
type fakePlanner struct {
	upgrade talosrelease.Upgrade
	err     error
}

func (p fakePlanner) PlanUpgrade(context.Context, string) (talosrelease.Upgrade, error) {
	return p.upgrade, p.err
}

// rootRow is the row of the description that pins the talos/pkg/machinery
// of the root module.
const rootRow = "| `talos/pkg/machinery` of the root module | v1.14.7 | v1.15.0 |"

// driverUpgrade is an upgrade of the patches and the root module.
func driverUpgrade() talosrelease.Upgrade {
	return talosrelease.Upgrade{
		Organization: organization,
		Revision:     baseCommit,
		From: talosrelease.Versions{
			TalosVersion: currentTalos, PkgsVersion: "v1.14.0-74-g0d77e64",
			VendorHashes: map[string]string{moduleA: "sha256-a-old"},
		},
		To: talosrelease.Versions{
			TalosVersion: latestTalos, PkgsVersion: latestPkgs,
			VendorHashes: map[string]string{moduleA: "sha256-a-new"},
		},
		RootMachinery: rootMachinery,
		Files:         map[string][]byte{versionsA: []byte(wantTalosJSON)},
	}
}

func TestDriverPlan(t *testing.T) {
	t.Parallel()

	change, err := talosrelease.NewDriver(fakePlanner{upgrade: driverUpgrade()}).
		Plan(t.Context(), talosrelease.Spec(organization))
	if err != nil {
		t.Fatal(err)
	}

	if want := "feat(tools): build the nicklasfrahm-dev patches against talos v1.15.0"; change.Title != want {
		t.Errorf("got title %q, want %q", change.Title, want)
	}

	if change.Base != baseCommit || !change.AutoMerge || string(change.Files[versionsA]) != wantTalosJSON {
		t.Errorf("got change based on %s with auto-merge %t and files %v, want it based on %s with auto-merge",
			change.Base, change.AutoMerge, change.Files, baseCommit)
	}

	for _, want := range []string{
		"| `talosVersion` | v1.14.9 | v1.15.0 |",
		"| `pkgsVersion` | v1.14.0-74-g0d77e64 | " + latestPkgs + " |",
		"| `vendorHash` of `" + moduleA + "` | `sha256-a-old` | `sha256-a-new` |",
		"The root module requires that `talos/pkg/machinery` too",
		rootRow,
	} {
		if !strings.Contains(change.Description, want) {
			t.Errorf("got description\n%s\nwant it to contain %s", change.Description, want)
		}
	}
}

func TestDriverPlanWithoutRoot(t *testing.T) {
	t.Parallel()

	upgrade := driverUpgrade()
	upgrade.RootMachinery = ""

	change, err := talosrelease.NewDriver(fakePlanner{upgrade: upgrade}).Plan(t.Context(), talosrelease.Spec(organization))
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(change.Description, "root module") {
		t.Errorf("got description\n%s\nwant it not to mention the root module", change.Description)
	}
}

func TestDriverPlanErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		err         error
		wantInvalid bool
	}{
		{name: upToDate, err: talosrelease.ErrUpToDate, wantInvalid: true},
		{name: "not found", err: talosrelease.ErrNotFound, wantInvalid: true},
		{name: "invalid talos.json", err: talosrelease.ErrInvalidVersions, wantInvalid: true},
		{name: "transient", err: errBoom},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			_, err := talosrelease.NewDriver(fakePlanner{err: testCase.err}).Plan(t.Context(), talosrelease.Spec(organization))
			if !errors.Is(err, testCase.err) || errors.Is(err, task.ErrInvalid) != testCase.wantInvalid {
				t.Fatalf("got %v, want %v, invalid %t", err, testCase.err, testCase.wantInvalid)
			}
		})
	}
}

func TestSpec(t *testing.T) {
	t.Parallel()

	spec := talosrelease.Spec(organization)
	if spec.Type != task.TalosRelease || spec.Application != organization || spec.Version != "" || spec.Targets != nil {
		t.Fatalf("got %+v, want a TalosRelease of %s", spec, organization)
	}
}
