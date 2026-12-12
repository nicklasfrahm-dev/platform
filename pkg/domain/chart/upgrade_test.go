package chart_test

import (
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/chart"
	"github.com/nicklasfrahm-dev/platform/pkg/helmrepo"
)

const (
	// currentDex is the version of the dex dependency in dexChart.
	currentDex = "0.24.1"
	// patchVersion is the version after a patch update of 1.0.0.
	patchVersion = "1.0.1"
	// multiChart has dependencies with updates of different sizes.
	multiChart = `# The app.
name: app
version: 1.4.2 # bumped by up
appVersion: v9.0.0
dependencies:
  - name: a
    version: 1.0.0
    repository: https://example.com
  - name: b
    version: '2.3.4'
    repository: https://example.com
  - name: c
    version: 1.0.0
    repository: https://example.com
`
	// multiChartUpgraded is multiChart after the upgrade.
	multiChartUpgraded = `# The app.
name: app
version: 2.0.0 # bumped by up
appVersion: v9.0.0
dependencies:
  - name: a
    version: 1.0.1
    repository: https://example.com
  - name: b
    version: '3.0.0'
    repository: https://example.com
  - name: c
    version: 1.0.0
    repository: https://example.com
`
	// flowChart declares its dependency in flow style.
	flowChart = "name: app\nversion: 0.1.0\nappVersion: v1.0.0\ndependencies:\n" +
		"  - {name: a, version: 1.0.0, repository: r}\n"
)

func newUpgradeService(source string, upstream staticUpstream) *chart.Service {
	return chart.NewService(chart.NewRepository(staticSource{files: fstest.MapFS{
		"charts/app/Chart.yaml": {Data: []byte(source)},
	}}), upstream, helmrepo.Newer)
}

type planUpgradeTest struct {
	name     string
	source   string
	upstream staticUpstream
	version  string
	content  string
	err      error
}

func planUpgradeTests() []planUpgradeTest {
	return []planUpgradeTest{
		{
			name:     "minor update keeps quotes and comments",
			source:   dexChart,
			upstream: staticUpstream{dexName: latestDex},
			version:  "1.3.0",
			content: `apiVersion: v2
type: application
name: dex
description: Dex.
version: 1.3.0
appVersion: "0.25.0"
dependencies:
  - name: dex
    version: 0.25.0
    repository: "https://charts.dexidp.io"
    condition: dex.enabled
`,
		},
		{
			name:     "largest change wins",
			source:   multiChart,
			upstream: staticUpstream{"a": patchVersion, "b": "3.0.0", "c": "1.0.0"},
			version:  "2.0.0",
			content:  multiChartUpgraded,
		},
		{
			name:     "patch update of a prefixed app version",
			source:   flowChart,
			upstream: staticUpstream{"a": patchVersion},
			version:  "0.1.1",
			content: "name: app\nversion: 0.1.1\nappVersion: v1.0.1\ndependencies:\n" +
				"  - {name: a, version: 1.0.1, repository: r}\n",
		},
		{
			name:     "up to date",
			source:   dexChart,
			upstream: staticUpstream{dexName: currentDex},
			err:      chart.ErrUpToDate,
		},
		{
			name:     "failed lookups are skipped",
			source:   dexChart,
			upstream: staticUpstream{},
			err:      chart.ErrUpToDate,
		},
		{
			name:     "invalid chart version",
			source:   "name: app\nversion: latest\ndependencies:\n  - {name: a, version: 1.0.0, repository: r}\n",
			upstream: staticUpstream{"a": patchVersion},
			err:      chart.ErrInvalidVersion,
		},
	}
}

func TestPlanUpgrade(t *testing.T) {
	t.Parallel()

	for _, testCase := range planUpgradeTests() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			service := newUpgradeService(testCase.source, testCase.upstream)

			upgrade, err := service.PlanUpgrade(t.Context(), "app", nil)
			if !errors.Is(err, testCase.err) {
				t.Fatalf("got error %v, want %v", err, testCase.err)
			}

			if testCase.err != nil {
				return
			}

			if upgrade.NewVersion != testCase.version {
				t.Errorf("got version %s, want %s", upgrade.NewVersion, testCase.version)
			}

			if upgrade.File != "charts/app/Chart.yaml" || upgrade.Revision != revision {
				t.Errorf("got %s at %s, want charts/app/Chart.yaml at %s", upgrade.File, upgrade.Revision, revision)
			}

			if string(upgrade.Content) != testCase.content {
				t.Errorf("got content:\n%s\nwant:\n%s", upgrade.Content, testCase.content)
			}
		})
	}
}

func TestPlanUpgradeNotFound(t *testing.T) {
	t.Parallel()

	_, err := newTestService().PlanUpgrade(t.Context(), "missing", nil)
	if !errors.Is(err, chart.ErrNotFound) {
		t.Fatalf("got %v, want %v", err, chart.ErrNotFound)
	}
}

func TestPlanUpgradeDependencies(t *testing.T) {
	t.Parallel()

	upgrade, err := newTestService().PlanUpgrade(t.Context(), dexName, nil)
	if err != nil {
		t.Fatal(err)
	}

	want := chart.DependencyUpgrade{Name: dexName, From: currentDex, To: latestDex, Level: chart.Minor}
	if len(upgrade.Dependencies) != 1 || upgrade.Dependencies[0] != want {
		t.Fatalf("got %+v, want [%+v]", upgrade.Dependencies, want)
	}

	if upgrade.Level != chart.Minor || upgrade.AppVersion != currentDex || upgrade.NewAppVersion != latestDex {
		t.Fatalf("got %s bump with app version %s → %s", upgrade.Level, upgrade.AppVersion, upgrade.NewAppVersion)
	}
}

func TestPlanUpgradePrefixes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		source   string
		upstream string
		content  string
	}{
		{
			// Jetstack publishes v1.21.3, which the repository spells 1.21.3.
			name:     "upstream adds a prefix",
			source:   "version: 1.0.1\nappVersion: \"1.19.1\"\ndependencies:\n  - name: a\n    version: 1.19.1\n",
			upstream: "v1.21.3",
			content:  "version: 1.1.0\nappVersion: \"1.21.3\"\ndependencies:\n  - name: a\n    version: 1.21.3\n",
		},
		{
			name:     "upstream drops the prefix",
			source:   "version: 1.0.1\nappVersion: v1.19.1\ndependencies:\n  - name: a\n    version: v1.19.1\n",
			upstream: "1.21.3",
			content:  "version: 1.1.0\nappVersion: v1.21.3\ndependencies:\n  - name: a\n    version: v1.21.3\n",
		},
		{
			name:     "app version keeps its own prefix",
			source:   "version: 1.0.1\nappVersion: v1.19.1\ndependencies:\n  - name: a\n    version: 1.19.1\n",
			upstream: "v1.19.2",
			content:  "version: 1.0.2\nappVersion: v1.19.2\ndependencies:\n  - name: a\n    version: 1.19.2\n",
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			upgrade, err := newUpgradeService(testCase.source, staticUpstream{"a": testCase.upstream}).
				PlanUpgrade(t.Context(), "app", nil)
			if err != nil {
				t.Fatal(err)
			}

			if string(upgrade.Content) != testCase.content {
				t.Errorf("got content:\n%s\nwant:\n%s", upgrade.Content, testCase.content)
			}

			// The description of the pull request shows what is written.
			if to := upgrade.Dependencies[0].To; !strings.Contains(testCase.content, "    version: "+to+"\n") {
				t.Errorf("got dependency upgrade to %s, which is not written", to)
			}
		})
	}
}

func TestSetValue(t *testing.T) {
	t.Parallel()

	const (
		release = "# Deployed by ArgoCD.\nchart:\n  name: dex\n  tag: \"1.0.0\" # pinned\nreplicas: 2\n"
		key     = "chart"
	)

	tests := []struct {
		name    string
		keys    []string
		want    string
		wantErr error
	}{
		{
			name: "keeps quotes and comments",
			keys: []string{key, "tag"},
			want: "# Deployed by ArgoCD.\nchart:\n  name: dex\n  tag: \"1.1.0\" # pinned\nreplicas: 2\n",
		},
		{name: "missing key", keys: []string{key, "version"}, wantErr: chart.ErrUnexpectedFormat},
		{name: "not a scalar", keys: []string{key}, wantErr: chart.ErrUnexpectedFormat},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got, err := chart.SetValue([]byte(release), testCase.keys, "1.1.0")
			if !errors.Is(err, testCase.wantErr) {
				t.Fatalf("got error %v, want %v", err, testCase.wantErr)
			}

			if string(got) != testCase.want {
				t.Errorf("got %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestPlanUpgradeOnly(t *testing.T) {
	t.Parallel()

	service := newUpgradeService(multiChart, staticUpstream{"a": patchVersion, "b": "3.0.0", "c": "1.0.0"})

	upgrade, err := service.PlanUpgrade(t.Context(), "app", []string{"a"})
	if err != nil {
		t.Fatal(err)
	}

	if len(upgrade.Dependencies) != 1 || upgrade.Dependencies[0].Name != "a" || upgrade.Level != chart.Patch {
		t.Fatalf("got %+v at level %v, want only a patch of a", upgrade.Dependencies, upgrade.Level)
	}

	_, err = service.PlanUpgrade(t.Context(), "app", []string{"a", "missing"})
	if !errors.Is(err, chart.ErrNotFound) {
		t.Fatalf("got %v for a missing dependency, want %v", err, chart.ErrNotFound)
	}
}

// tagKey is the key of the tags of release files.
const tagKey = "tag"

func TestValue(t *testing.T) {
	t.Parallel()

	source := []byte("chart:\n  name: dex\n  tag: \"1.2.0\"\n")

	got, err := chart.Value(source, []string{"chart", tagKey})
	if err != nil || got != "1.2.0" {
		t.Fatalf("got %q, %v, want 1.2.0", got, err)
	}

	_, err = chart.Value(source, []string{"image", tagKey})
	if !errors.Is(err, chart.ErrUnexpectedFormat) {
		t.Fatalf("got %v for a missing value, want %v", err, chart.ErrUnexpectedFormat)
	}
}
