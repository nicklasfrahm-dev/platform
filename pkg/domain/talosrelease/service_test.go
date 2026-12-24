package talosrelease_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/talosrelease"
	"github.com/nicklasfrahm-dev/platform/pkg/gomodule"
)

const (
	// organization is the organization whose patches are upgraded.
	organization = "nicklasfrahm-dev"
	// baseCommit is the commit of the snapshot.
	baseCommit = "base1"
	// olderTalos, currentTalos and latestTalos are Talos releases before,
	// at and after the one of the patches.
	olderTalos   = "v1.14.8"
	currentTalos = "v1.14.9"
	latestTalos  = "v1.15.0"
	// latestPkgs is the pkgs version of latestTalos.
	latestPkgs = "v1.15.0-12-gabcdef0"
	// rootMachinery is the talos/pkg/machinery of the root module before the
	// upgrade.
	rootMachinery = "v1.14.7"
	// upToDate names the test cases of patches that are up to date.
	upToDate = "up to date"

	// The installer modules and the paths of their files.
	moduleA   = "sbc-a/installers/a/src"
	moduleB   = "sbc-b/installers/b/src"
	goModA    = "patches/" + organization + "/" + moduleA + "/go.mod"
	goSumA    = "patches/" + organization + "/" + moduleA + "/go.sum"
	goModB    = "patches/" + organization + "/" + moduleB + "/go.mod"
	goSumB    = "patches/" + organization + "/" + moduleB + "/go.sum"
	versionsA = "patches/" + organization + "/talos.json"
)

// rootGoMod returns the go.mod of the root module, which requires
// talos/pkg/machinery at version.
func rootGoMod(version string) string {
	return "module root\n\nrequire " + talosrelease.MachineryModule + " " + version + "\n"
}

var errBoom = errors.New("boom")

// talosJSON is the talos.json of organization before the upgrade.
const talosJSON = `{
  "talosVersion": "v1.14.9",
  "pkgsVersion": "v1.14.0-74-g0d77e64",
  "vendorHashes": {
    "sbc-a/installers/a/src": "sha256-a-v1.14.9",
    "sbc-b/installers/b/src": "sha256-b-v1.14.9"
  }
}
`

// wantTalosJSON is the talos.json of organization after the upgrade.
const wantTalosJSON = `{
  "talosVersion": "v1.15.0",
  "pkgsVersion": "v1.15.0-12-gabcdef0",
  "vendorHashes": {
    "sbc-a/installers/a/src": "sha256-a-v1.15.0",
    "sbc-b/installers/b/src": "sha256-b-v1.15.0"
  }
}
`

// patchesFS returns a repository with the patches of organization, whose
// module b already has the go.sum of the upgrade, and of other
// organizations.
func patchesFS() fstest.MapFS {
	return fstest.MapFS{
		versionsA:                             {Data: []byte(talosJSON)},
		goModA:                                {Data: []byte("module a\n")},
		goSumA:                                {Data: []byte("sum a\n")},
		goModB:                                {Data: []byte("module b\n")},
		goSumB:                                {Data: []byte("sum " + latestTalos + "\n")},
		"go.mod":                              {Data: []byte(rootGoMod(rootMachinery))},
		"go.sum":                              {Data: []byte("sum root\n")},
		"patches/zeta/talos.json":             {Data: []byte(talosJSON)},
		"patches/without-talos/README.md":     {Data: []byte("No Talos release.\n")},
		"patches/without-talos/x/package.nix": {Data: []byte("{}\n")},
	}
}

// fakeConfig serves a snapshot of fsys.
type fakeConfig struct {
	fsys fs.FS
	err  error
}

func (c fakeConfig) Snapshot(context.Context) (*configuration.Snapshot, error) {
	if c.err != nil {
		return nil, c.err
	}

	return &configuration.Snapshot{FS: c.fsys, Revision: configuration.Revision{Commit: baseCommit}}, nil
}

// fakeReleases lists fixed tags of every repository.
type fakeReleases struct {
	tags []string
	err  error
}

func (r fakeReleases) Versions(context.Context, string) ([]string, error) {
	return r.tags, r.err
}

// fakePkgs returns latestPkgs for every release.
type fakePkgs struct {
	err error
}

func (p fakePkgs) PkgsVersion(context.Context, string) (string, error) {
	return latestPkgs, p.err
}

// fakeModules upgrades a module by appending the version to its go.mod,
// with a go.sum and vendorHash derived from its name and the version.
type fakeModules struct {
	mu    sync.Mutex
	calls []string
	err   error
}

func (m *fakeModules) Upgrade(_ context.Context, src fs.FS, module, version string) (gomodule.Upgrade, error) {
	goMod, err := fs.ReadFile(src, "go.mod")
	if err != nil {
		return gomodule.Upgrade{}, fmt.Errorf("failed to read go.mod: %w", err)
	}

	name := strings.TrimSpace(strings.TrimPrefix(string(goMod), "module "))

	m.mu.Lock()
	m.calls = append(m.calls, name+" "+module+"@"+version)
	m.mu.Unlock()

	if m.err != nil {
		return gomodule.Upgrade{}, m.err
	}

	return gomodule.Upgrade{
		GoMod:      []byte(string(goMod) + "// " + version + "\n"),
		GoSum:      []byte("sum " + version + "\n"),
		VendorHash: "sha256-" + name + "-" + version,
	}, nil
}

// Require upgrades the root module by appending the version to its go.mod,
// with a go.sum derived from the version and without a vendorHash.
func (m *fakeModules) Require(_ context.Context, src fs.FS, module, version string) (gomodule.Upgrade, error) {
	goMod, err := fs.ReadFile(src, "go.mod")
	if err != nil {
		return gomodule.Upgrade{}, fmt.Errorf("failed to read go.mod: %w", err)
	}

	m.mu.Lock()
	m.calls = append(m.calls, "root "+module+"@"+version)
	m.mu.Unlock()

	if m.err != nil {
		return gomodule.Upgrade{}, m.err
	}

	return gomodule.Upgrade{
		GoMod: []byte(string(goMod) + "// " + version + "\n"),
		GoSum: []byte("sum " + version + "\n"),
	}, nil
}

// stableTags are Talos tags whose latest stable release is latestTalos.
func stableTags() []string {
	return []string{olderTalos, currentTalos, latestTalos, "v1.15.1-beta.0", "v1.16.0-alpha.1", "1.14.10+build"}
}

func newService(fsys fs.FS, tags []string, pkgsErr error, modules *fakeModules) *talosrelease.Service {
	return talosrelease.NewService(fakeConfig{fsys: fsys}, fakeReleases{tags: tags}, fakePkgs{err: pkgsErr}, modules)
}

func TestPlanUpgrade(t *testing.T) {
	t.Parallel()

	modules := &fakeModules{}

	upgrade, err := newService(patchesFS(), stableTags(), nil, modules).PlanUpgrade(t.Context(), organization)
	if err != nil {
		t.Fatal(err)
	}

	if upgrade.Organization != organization || upgrade.Revision != baseCommit {
		t.Errorf("got upgrade of %s at %s, want %s at %s", upgrade.Organization, upgrade.Revision, organization, baseCommit)
	}

	if upgrade.From.TalosVersion != currentTalos || upgrade.To.TalosVersion != latestTalos ||
		upgrade.To.PkgsVersion != latestPkgs {
		t.Errorf("got upgrade from %+v to %+v, want Talos %s to %s with pkgs %s",
			upgrade.From, upgrade.To, currentTalos, latestTalos, latestPkgs)
	}

	upgraded := talosrelease.MachineryModule + "@" + latestTalos

	wantCalls := []string{"a " + upgraded, "b " + upgraded, "root " + upgraded}
	if !slices.Equal(modules.calls, wantCalls) {
		t.Errorf("got module upgrades %v, want %v", modules.calls, wantCalls)
	}

	if upgrade.RootMachinery != rootMachinery {
		t.Errorf("got root machinery %q, want %q", upgrade.RootMachinery, rootMachinery)
	}

	// The go.sum of module b already is that of the upgrade.
	checkFiles(t, upgrade.Files, map[string]string{
		versionsA: wantTalosJSON,
		goModA:    "module a\n// " + latestTalos + "\n",
		goSumA:    "sum " + latestTalos + "\n",
		goModB:    "module b\n// " + latestTalos + "\n",
		"go.mod":  rootGoMod(rootMachinery) + "// " + latestTalos + "\n",
		"go.sum":  "sum " + latestTalos + "\n",
	})

	if got := upgrade.Modules(); !slices.Equal(got, []string{moduleA, moduleB}) {
		t.Errorf("got modules %v, want %v", got, []string{moduleA, moduleB})
	}
}

func TestPlanUpgradeRootUnchanged(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		goMod string
	}{
		{name: "no root module"},
		{name: "without talos/pkg/machinery", goMod: "module root\n"},
		{name: "at the release", goMod: rootGoMod(latestTalos)},
		{name: "newer than the release", goMod: rootGoMod("v1.16.0")},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			fsys := patchesFS()
			delete(fsys, "go.mod")

			if testCase.goMod != "" {
				fsys["go.mod"] = &fstest.MapFile{Data: []byte(testCase.goMod)}
			}

			modules := &fakeModules{}

			upgrade, err := newService(fsys, stableTags(), nil, modules).PlanUpgrade(t.Context(), organization)
			if err != nil {
				t.Fatal(err)
			}

			if upgrade.RootMachinery != "" || upgrade.Files["go.mod"] != nil || upgrade.Files["go.sum"] != nil ||
				slices.ContainsFunc(modules.calls, func(call string) bool { return strings.HasPrefix(call, "root ") }) {
				t.Errorf("got root machinery %q, files %v and module upgrades %v, want the root module unchanged",
					upgrade.RootMachinery, slices.Sorted(maps.Keys(upgrade.Files)), modules.calls)
			}
		})
	}
}

// checkFiles checks that files are those of want.
func checkFiles(t *testing.T, files map[string][]byte, want map[string]string) {
	t.Helper()

	if got := slices.Sorted(maps.Keys(files)); !slices.Equal(got, slices.Sorted(maps.Keys(want))) {
		t.Fatalf("got files %v, want %v", got, slices.Sorted(maps.Keys(want)))
	}

	for file, content := range want {
		if got := string(files[file]); got != content {
			t.Errorf("got %s\n%s\nwant\n%s", file, got, content)
		}
	}
}

//nolint:funlen // A table of test cases.
func TestPlanUpgradeErrors(t *testing.T) {
	t.Parallel()

	invalid := func(content string) fstest.MapFS {
		fsys := patchesFS()
		fsys[versionsA] = &fstest.MapFile{Data: []byte(content)}

		return fsys
	}

	tests := []struct {
		name         string
		fsys         fs.FS
		organization string
		tags         []string
		pkgsErr      error
		modulesErr   error
		want         error
	}{
		{name: upToDate, tags: []string{currentTalos, "v1.15.0-rc.0"}, want: talosrelease.ErrUpToDate},
		{name: "newer than the latest release", tags: []string{olderTalos}, want: talosrelease.ErrUpToDate},
		{name: "no talos.json", organization: "without-talos", want: talosrelease.ErrNotFound},
		{name: "unknown organization", organization: "missing", want: talosrelease.ErrNotFound},
		{name: "path as organization", organization: "../patches", want: talosrelease.ErrNotFound},
		{name: "nested organization", organization: "nicklasfrahm-dev/sbc-a", want: talosrelease.ErrNotFound},
		{name: "malformed talos.json", fsys: invalid("{"), want: talosrelease.ErrInvalidVersions},
		{name: "unknown field", fsys: invalid(`{"talosVersion":"v1.14.9","extra":1}`), want: talosrelease.ErrInvalidVersions},
		{name: "invalid version", fsys: invalid(`{"talosVersion":"latest"}`), want: talosrelease.ErrInvalidVersions},
		{
			name: "module outside of the organization",
			fsys: invalid(`{"talosVersion":"v1.14.9","vendorHashes":{"../x":"sha256-x"}}`),
			want: talosrelease.ErrInvalidVersions,
		},
		{name: "pkgs version unavailable", pkgsErr: errBoom, want: errBoom},
		{name: "module upgrade fails", modulesErr: errBoom, want: errBoom},
		{name: "no stable release", tags: []string{"v1.15.0-beta.0"}, want: talosrelease.ErrNoRelease},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			fsys := testCase.fsys
			if fsys == nil {
				fsys = patchesFS()
			}

			tags := testCase.tags
			if tags == nil {
				tags = stableTags()
			}

			name := testCase.organization
			if name == "" {
				name = organization
			}

			service := newService(fsys, tags, testCase.pkgsErr, &fakeModules{err: testCase.modulesErr})

			_, err := service.PlanUpgrade(t.Context(), name)
			if err == nil {
				t.Fatal("got no error")
			}

			if testCase.want != nil && !errors.Is(err, testCase.want) {
				t.Fatalf("got %v, want %v", err, testCase.want)
			}
		})
	}
}

func TestOrganizations(t *testing.T) {
	t.Parallel()

	got, err := newService(patchesFS(), stableTags(), nil, &fakeModules{}).Organizations(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{organization, "zeta"}; !slices.Equal(got, want) {
		t.Fatalf("got organizations %v, want %v", got, want)
	}
}

func TestStatus(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		tags         []string
		wantLatest   string
		wantOutdated bool
	}{
		{name: "outdated", tags: stableTags(), wantLatest: latestTalos, wantOutdated: true},
		{name: upToDate, tags: []string{olderTalos, currentTalos}, wantLatest: currentTalos},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			status, err := newService(patchesFS(), testCase.tags, nil, &fakeModules{}).Status(t.Context(), organization)
			if err != nil {
				t.Fatal(err)
			}

			if status.TalosVersion != currentTalos || status.LatestVersion != testCase.wantLatest ||
				status.Outdated() != testCase.wantOutdated {
				t.Fatalf("got %+v, outdated %t, want Talos %s, latest %s, outdated %t", status, status.Outdated(),
					currentTalos, testCase.wantLatest, testCase.wantOutdated)
			}
		})
	}
}

func TestStatusErrors(t *testing.T) {
	t.Parallel()

	_, err := talosrelease.NewService(fakeConfig{fsys: patchesFS()}, fakeReleases{err: errBoom}, fakePkgs{},
		&fakeModules{}).Status(t.Context(), organization)
	if !errors.Is(err, errBoom) {
		t.Fatalf("got %v, want %v", err, errBoom)
	}

	_, err = talosrelease.NewService(fakeConfig{err: errBoom}, fakeReleases{}, fakePkgs{}, &fakeModules{}).
		Organizations(t.Context())
	if !errors.Is(err, errBoom) {
		t.Fatalf("got %v, want %v", err, errBoom)
	}
}
