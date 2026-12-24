package rollout_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/argocd"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/rollout"
	"github.com/nicklasfrahm-dev/platform/pkg/talos"
	"github.com/nicklasfrahm-dev/platform/pkg/talos/talostest"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

var (
	errUnavailable = errors.New("unavailable")
)

// newBundle generates an encoded secret bundle.
func newBundle(t *testing.T) string {
	t.Helper()

	data, err := talos.NewSecretBundle()
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

// Files of repository and the hosts of its clusters.
const (
	cph02Meta  = "clusters/cph02/meta.yaml"
	cph02Patch = "clusters/cph02/patches/00-dns.yaml"
	cph99Meta  = "clusters/cph99/meta.yaml"
	hel01Meta  = "clusters/hel01/meta.yaml"
	readme     = "clusters/README.md"
	chart      = "charts/up/Chart.yaml"
	cph02Host  = "10.0.20.1"
	hel01Host  = "10.1.0.1"
	cph02      = "cph02"
	hel01      = "hel01"
	// removedCluster is a cluster that is not in repository.
	removedCluster = "old01"
)

func meta(name, host string) string {
	return fmt.Sprintf("name: %s\nendpoint: https://%s.example.com:6443\ndomain: example.com\n"+
		"pools:\n  - name: controlplane\n    role: controlplane\n    nodes:\n      - name: a\n        host: %s\n",
		name, name, host)
}

func repository() fstest.MapFS {
	return fstest.MapFS{
		cph02Meta:  {Data: []byte(meta(cph02, cph02Host))},
		cph02Patch: {Data: []byte("machine:\n  sysctls:\n    vm.test: \"1\"\n")},
		cph99Meta:  {Data: []byte(meta("cph99", "10.0.99.1"))},
		hel01Meta:  {Data: []byte(meta(hel01, hel01Host))},
		readme:     {Data: []byte("# Clusters\n")},
		chart:      {Data: []byte("name: up\n")},
	}
}

// staticSource serves fsys at the pushed commit, in repository with
// message.
type staticSource struct {
	fsys       fstest.MapFS
	commit     string
	repository string
	message    string
}

func (s *staticSource) Sync(_ context.Context, target configuration.Revision) (configuration.Revision, error) {
	s.commit = target.Commit

	return target, nil
}

func (s *staticSource) Snapshot(context.Context) (*configuration.Snapshot, error) {
	return &configuration.Snapshot{FS: s.fsys, Revision: configuration.Revision{
		Repository: s.repository, Commit: s.commit, Message: s.message,
	}}, nil
}

// staticBundles holds the secret bundles of the clusters by name.
type staticBundles struct {
	bundles map[string]string
	err     error
}

func (s staticBundles) GetClusterSecretBundle(_ context.Context, name string) (secret.ClusterSecretBundle, error) {
	if s.err != nil {
		return secret.ClusterSecretBundle{}, s.err
	}

	value, ok := s.bundles[name]
	if !ok {
		return secret.ClusterSecretBundle{}, secret.ErrNotFound
	}

	return secret.ClusterSecretBundle{Spec: secret.ClusterSecretBundleSpec{Value: value}}, nil
}

// handleCase is a push handled by a Handler of repository, whose tasks fail
// with createErr.
type handleCase struct {
	name       string
	push       argocd.Push
	bundles    staticBundles
	createErr  error
	wantQueued []string
	wantErr    bool
}

func TestHandle(t *testing.T) {
	t.Parallel()

	bundle := newBundle(t)
	imported := staticBundles{bundles: map[string]string{cph02: bundle, hel01: bundle}}

	tests := []handleCase{
		{
			name:       "changed clusters with secret bundle",
			push:       argocd.Push{Files: []string{chart, readme, cph02Patch, cph99Meta}},
			bundles:    imported,
			wantQueued: []string{cph02},
		},
		{
			name:       "truncated push",
			push:       argocd.Push{Truncated: true},
			bundles:    imported,
			wantQueued: []string{cph02, hel01},
		},
		{
			name:    "removed cluster",
			push:    argocd.Push{Files: []string{"clusters/" + removedCluster + "/meta.yaml"}},
			bundles: staticBundles{bundles: map[string]string{removedCluster: bundle}},
		},
		{name: "no cluster changed", push: argocd.Push{Files: []string{chart}}},
		{
			name:    "secret provider fails",
			push:    argocd.Push{Files: []string{cph02Meta}},
			bundles: staticBundles{err: fmt.Errorf("%w: %w", secret.ErrProvider, errUnavailable)},
			wantErr: true,
		},
		{
			// The queued rollout rolls out the pushed commit when it starts.
			name:       "rollout already queued",
			push:       argocd.Push{Files: []string{cph02Meta, hel01Meta}},
			bundles:    imported,
			createErr:  fmt.Errorf("%w: TalosRollout/cph02", task.ErrConflict),
			wantQueued: []string{cph02, hel01},
		},
		{
			name:       "task cannot be created",
			push:       argocd.Push{Files: []string{cph02Meta}},
			bundles:    imported,
			createErr:  errUnavailable,
			wantQueued: []string{cph02},
			wantErr:    true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			test.run(t)
		})
	}
}

func (test handleCase) run(t *testing.T) {
	t.Helper()

	evt, err := argocd.PushEvent(argocd.Push{
		Repository: "https://github.com/example/platform", Branch: "main", After: "abc",
		Files: test.push.Files, Truncated: test.push.Truncated,
	})
	if err != nil {
		t.Fatal(err)
	}

	tasks := &fakeTasks{err: test.createErr}
	nodes := &talostest.Nodes{}
	handler := rollout.NewHandler(rollout.Options{
		Source:  &staticSource{fsys: repository()},
		Bundles: test.bundles,
		Dial:    nodes.Dialer,
		Tasks:   tasks,
		Logger:  slog.New(slog.DiscardHandler),
	})

	err = handler.Handle(t.Context(), evt)
	if (err != nil) != test.wantErr {
		t.Fatalf("Handle() error = %v, want error %t", err, test.wantErr)
	}

	queued := make([]string, 0, len(tasks.specs))

	for _, spec := range tasks.specs {
		if spec.Type != task.TalosRollout {
			t.Fatalf("got task %+v, want a TalosRollout", spec)
		}

		queued = append(queued, spec.Application)
	}

	if !slices.Equal(queued, test.wantQueued) {
		t.Fatalf("got rollouts of %q queued, want %q", queued, test.wantQueued)
	}

	// The tasks roll out the clusters, not the handler.
	if calls := nodes.Calls(); len(calls) != 0 {
		t.Fatalf("got calls %q, want no node touched", calls)
	}
}

func TestClusters(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		push argocd.Push
		want []string
	}{
		{
			name: "files",
			push: argocd.Push{Files: []string{
				hel01Meta, cph02Meta, cph02Patch, readme, "deploy/clusters/cph02/platform/up.yml",
			}},
			want: []string{cph02, hel01},
		},
		{name: "truncated", push: argocd.Push{Truncated: true}, want: []string{cph02, "cph99", hel01}},
		{name: "none", push: argocd.Push{Files: []string{chart}}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := rollout.Clusters(repository(), test.push)
			if err != nil || !slices.Equal(got, test.want) {
				t.Fatalf("Clusters() = %q, %v, want %q", got, err, test.want)
			}
		})
	}
}

// upgradeInstaller is the installer of cph02 in upgradeRepository.
const upgradeInstaller = "factory.example.com/installer:v1.14.8"

// upgradeRepository returns repository, in which cph02 pins a newer version
// of Talos than its node runs.
func upgradeRepository() fstest.MapFS {
	fsys := repository()
	fsys[cph02Meta] = &fstest.MapFile{Data: []byte(meta(cph02, cph02Host) + "talosVersion: v1.14.8\nkubernetesVersion: " +
		talostest.KubernetesVersion + "\n")}
	fsys["clusters/cph02/patches/10-role-cp-install.yaml"] = &fstest.MapFile{
		Data: []byte("apiVersion: v1alpha1\nkind: UnattendedInstallConfig\ninstaller:\n  image: " + upgradeInstaller + "\n"),
	}

	return fsys
}

// fakeTasks records the tasks it creates and fails with err.
type fakeTasks struct {
	mu    sync.Mutex
	specs []task.TaskSpec
	err   error
}

func (f *fakeTasks) Create(_ context.Context, spec task.TaskSpec) (task.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.specs = append(f.specs, spec)

	return task.Task{}, f.err
}

// stepContext runs the steps of a workflow right away and records their
// names.
type stepContext struct {
	context.Context //nolint:containedctx // A workflow.Context is a context.

	steps []string
}

func (*stepContext) ID() string                   { return "test" }
func (*stepContext) Trace() map[string]string     { return nil }
func (*stepContext) Patched(string) (bool, error) { return true, nil }
func (*stepContext) DeprecatePatch(string) error  { return nil }

func (c *stepContext) Step(name string, fn workflow.StepFunc) (json.RawMessage, error) {
	c.steps = append(c.steps, name)

	return fn(c.Context)
}

// stepProgress records the steps of the plan that start or drift among the
// steps of its context, as start/<index> and drifted/<index>.
type stepProgress struct {
	ctx *stepContext
}

func (p stepProgress) Start(_ workflow.Context, index int) error {
	p.ctx.steps = append(p.ctx.steps, "start/"+strconv.Itoa(index))

	return nil
}

func (p stepProgress) Drift(_ workflow.Context, index int) error {
	p.ctx.steps = append(p.ctx.steps, "drifted/"+strconv.Itoa(index))

	return nil
}

// newRollouts returns the executor of the rollouts of upgradeRepository.
func newRollouts(nodes *talostest.Nodes, bundles staticBundles) *rollout.Rollouts {
	return rollout.NewRollouts(rollout.Options{
		Source:       &staticSource{fsys: upgradeRepository()},
		Bundles:      bundles,
		Dial:         nodes.Dialer,
		Kubernetes:   nodes.Kubernetes,
		CheckRemoved: nodes.CheckRemoved,
		Manifests:    nodes.SyncManifests,
		PollInterval: time.Millisecond,
		Logger:       slog.New(slog.DiscardHandler),
	})
}

// rolloutExecuteTest is a rollout of the node a of cph02, the steps that it
// plans and executes, what the plan upgrades, the upgrades that it requests
// and how many configs it applies to a, once unless set.
type rolloutExecuteTest struct {
	name             string
	nodes            *talostest.Nodes
	wantPlanSteps    []task.TaskStep
	wantPlanUpgrades []task.TaskUpgrade
	wantSteps        []string
	wantUpgrades     []string
	wantApplied      int
}

// pendingNodeSteps returns the pending steps called names of the node a.
func pendingNodeSteps(names ...string) []task.TaskStep {
	steps := make([]task.TaskStep, 0, len(names))
	for _, name := range names {
		steps = append(steps, task.TaskStep{Name: name, Target: "a", Phase: task.TaskStepPhasePending})
	}

	return steps
}

func rolloutExecuteTests() []rolloutExecuteTest {
	return []rolloutExecuteTest{
		{
			name:             "node behind",
			nodes:            &talostest.Nodes{},
			wantPlanSteps:    pendingNodeSteps("UpgradeTalos", "WaitForUpgrade", "ApplyConfig"),
			wantPlanUpgrades: []task.TaskUpgrade{task.TaskUpgradeTalos},
			wantSteps:        []string{start0, "upgrade/a", start1, "upgraded/a", "start/2", applyA},
			wantUpgrades:     []string{cph02Host + " upgrade " + upgradeInstaller},
		},
		{
			name:          "node up to date",
			nodes:         &talostest.Nodes{Versions: map[string]string{cph02Host: "v1.14.8"}},
			wantPlanSteps: pendingNodeSteps("ApplyConfig"),
			wantSteps:     []string{start0, applyA},
		},
		{
			name: "kubelet behind",
			nodes: &talostest.Nodes{
				Versions:           map[string]string{cph02Host: "v1.14.8"},
				KubernetesVersions: map[string]string{cph02Host: olderKubernetes},
			},
			// The config keeps the images of Kubernetes, which are then
			// upgraded one component after another, as talosctl upgrade-k8s
			// does.
			wantPlanSteps: append(pendingNodeSteps("ApplyConfig", "PullImages", "UpgradeAPIServer",
				"UpgradeControllerManager", "UpgradeScheduler", "UpgradeKubelet"),
				task.TaskStep{Name: "SyncManifests", Target: cph02, Phase: task.TaskStepPhasePending}),
			wantPlanUpgrades: []task.TaskUpgrade{task.TaskUpgradeKubernetes},
			wantSteps: []string{
				start0, applyA, start1, "pull/a", "start/2", "kube-apiserver/a", "start/3",
				"kube-controller-manager/a", "start/4", "kube-scheduler/a", "start/5", "kubelet/a", "start/6",
				"manifests/" + cph02,
			},
			wantApplied: 5,
		},
	}
}

func TestRolloutsExecute(t *testing.T) {
	t.Parallel()

	for _, test := range rolloutExecuteTests() {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			rollouts := newRollouts(test.nodes, staticBundles{bundles: map[string]string{cph02: newBundle(t)}})
			spec := task.TaskSpec{Type: task.TalosRollout, Application: cph02}

			plan, err := rollouts.Plan(t.Context(), spec)
			if err != nil {
				t.Fatal(err)
			}

			// The plan is recorded, so it must not contain the secret bundle.
			if strings.Contains(string(plan.Data), "secrets") {
				t.Fatalf("got plan %s, want no secrets", plan.Data)
			}

			if !reflect.DeepEqual(plan.Steps, test.wantPlanSteps) {
				t.Fatalf("got plan steps %+v, want %+v", plan.Steps, test.wantPlanSteps)
			}

			if !slices.Equal(plan.Upgrades, test.wantPlanUpgrades) {
				t.Fatalf("got plan upgrades %q, want %q", plan.Upgrades, test.wantPlanUpgrades)
			}

			ctx := &stepContext{Context: t.Context()}

			err = rollouts.Execute(ctx, spec, plan.Data, stepProgress{ctx: ctx})
			if err != nil {
				t.Fatal(err)
			}

			if !slices.Equal(ctx.steps, test.wantSteps) {
				t.Fatalf("got steps %q, want %q", ctx.steps, test.wantSteps)
			}

			if got := upgradeCalls(test.nodes); !slices.Equal(got, test.wantUpgrades) {
				t.Fatalf("got upgrades %q, want %q", got, test.wantUpgrades)
			}

			if applied := test.nodes.AppliedHosts(); !slices.Equal(applied,
				slices.Repeat([]string{cph02Host}, max(test.wantApplied, 1))) {
				t.Fatalf("got configs applied to %q, want %d to %s", applied, max(test.wantApplied, 1), cph02Host)
			}
		})
	}
}

func TestRolloutsPlanCommit(t *testing.T) {
	t.Parallel()

	const sha = "9f2c1e4b7a0d3c6e8f1a2b3c4d5e6f708192a3b4"

	tests := []struct {
		name       string
		repository string
		wantURL    string
	}{
		{ //nolint:gosec // A fake credential, which must not leak into the task.
			// Credentials of the repository never end up in the task.
			name:       "repository with credentials",
			repository: "https://x-access-token:secret@github.com/example/platform.git",
			wantURL:    "https://github.com/example/platform/commit/" + sha,
		},
		{name: "repository without web page", repository: "git@github.com:example/platform.git"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			rollouts := rollout.NewRollouts(rollout.Options{
				Source: &staticSource{
					fsys: upgradeRepository(), commit: sha, repository: test.repository,
					message: "feat(config): upgrade prd-cph02 to talos v1.14.8 (#623)\n\nCo-Authored-By: someone\n",
				},
				Bundles: staticBundles{bundles: map[string]string{cph02: newBundle(t)}},
				Dial:    (&talostest.Nodes{}).Dialer,
				Logger:  slog.New(slog.DiscardHandler),
			})

			plan, err := rollouts.Plan(t.Context(), task.TaskSpec{Type: task.TalosRollout, Application: cph02})
			if err != nil {
				t.Fatal(err)
			}

			want := task.TaskCommit{
				Sha: sha, Title: "feat(config): upgrade prd-cph02 to talos v1.14.8 (#623)", Url: test.wantURL,
			}
			if plan.Commit == nil || *plan.Commit != want {
				t.Fatalf("got commit %+v, want %+v", plan.Commit, want)
			}
		})
	}
}

func TestRolloutsPlanInvalid(t *testing.T) {
	t.Parallel()

	bundle := newBundle(t)
	untagged := upgradeRepository()
	untagged["clusters/cph02/patches/10-role-cp-install.yaml"] = &fstest.MapFile{
		Data: []byte("apiVersion: v1alpha1\nkind: UnattendedInstallConfig\ninstaller:\n  image: example/installer:v1.14.7\n"),
	}
	// Talos 1.14 does not support Kubernetes 1.38.
	unsupported := upgradeRepository()
	unsupported[cph02Meta] = &fstest.MapFile{
		Data: []byte(meta(cph02, cph02Host) + "talosVersion: v1.14.8\nkubernetesVersion: v1.38.0\n"),
	}

	tests := []struct {
		name    string
		cluster string
		fsys    fstest.MapFS
		bundles staticBundles
	}{
		{name: "installer not tagged", cluster: cph02, fsys: untagged, bundles: staticBundles{
			bundles: map[string]string{cph02: bundle},
		}},
		{name: "kubernetes unsupported", cluster: cph02, fsys: unsupported, bundles: staticBundles{
			bundles: map[string]string{cph02: bundle},
		}},
		{name: "no secret bundle", cluster: cph02, fsys: upgradeRepository()},
		{name: "removed cluster", cluster: removedCluster, fsys: upgradeRepository(), bundles: staticBundles{
			bundles: map[string]string{removedCluster: bundle},
		}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			rollouts := rollout.NewRollouts(rollout.Options{
				Source:  &staticSource{fsys: test.fsys},
				Bundles: test.bundles,
				Dial:    (&talostest.Nodes{}).Dialer,
				Logger:  slog.New(slog.DiscardHandler),
			})

			_, err := rollouts.Plan(t.Context(), task.TaskSpec{Type: task.TalosRollout, Application: test.cluster})
			if !errors.Is(err, task.ErrInvalid) {
				t.Fatalf("Plan() error = %v, want %v", err, task.ErrInvalid)
			}
		})
	}
}

// upgradeCalls returns the calls that told nodes to upgrade.
func upgradeCalls(nodes *talostest.Nodes) []string {
	var calls []string

	for _, call := range nodes.Calls() {
		if strings.Contains(call, " upgrade ") {
			calls = append(calls, call)
		}
	}

	return calls
}

// The host of the node b of cph02 in driftRepository, the version of Talos
// that its nodes run, and the steps that start the rollout of the node a and
// apply its config.
const (
	driftHost    = "10.0.20.2"
	driftVersion = "v1.14.8"
	start0       = "start/0"
	start1       = "start/1"
	applyA       = "apply/a"
	applyB       = "apply/b"
	driftA       = "drift/a"
	// olderKubernetes is older than the version of Kubernetes of
	// upgradeRepository.
	olderKubernetes = "v1.37.2"
)

// driftRepository is upgradeRepository with the nodes a and b of cph02,
// which run its version of Talos.
func driftRepository() fstest.MapFS {
	fsys := upgradeRepository()
	nodeB := "      - name: b\n        host: " + driftHost + "\n"
	fsys[cph02Meta] = &fstest.MapFile{
		Data: []byte(meta(cph02, cph02Host) + nodeB + "talosVersion: " + driftVersion + "\n"),
	}

	return fsys
}

// rolloutDriftTest is a rollout of the nodes a and b of driftRepository, of
// which a fails, the steps that it executes, whether it drifts and the hosts
// that configs are applied to.
type rolloutDriftTest struct {
	name  string
	nodes *talostest.Nodes
	// repository is driftRepository unless set.
	repository  fstest.MapFS
	wantSteps   []string
	wantDrift   bool
	wantApplied []string
}

// kubernetesDriftRepository is driftRepository, in which b is a worker and
// cph02 pins talostest.KubernetesVersion.
func kubernetesDriftRepository() fstest.MapFS {
	fsys := upgradeRepository()
	worker := "  - name: workers\n    role: worker\n    nodes:\n      - name: b\n        host: " + driftHost + "\n"
	fsys[cph02Meta] = &fstest.MapFile{Data: []byte(meta(cph02, cph02Host) + worker + "talosVersion: " + driftVersion +
		"\nkubernetesVersion: " + talostest.KubernetesVersion + "\n")}

	return fsys
}

// kubernetesDriftSteps returns the steps of the upgrade of Kubernetes of
// kubernetesDriftRepository after both configs were applied, in which the
// steps at drifted drift.
func kubernetesDriftSteps(drifted ...int) []string {
	names := []string{
		"pull/a", "pull/b", "kube-apiserver/a", "kube-controller-manager/a", "kube-scheduler/a", "kubelet/a", "kubelet/b",
		"manifests/" + cph02,
	}
	steps := make([]string, 0, 2*len(names))

	for index, name := range names {
		step := index + 2

		steps = append(steps, "start/"+strconv.Itoa(step))
		if slices.Contains(drifted, step) {
			steps = append(steps, "drifted/"+strconv.Itoa(step))
		} else {
			steps = append(steps, name)
		}
	}

	return steps
}

func rolloutDriftTests() []rolloutDriftTest {
	upToDate := map[string]string{cph02Host: driftVersion, driftHost: driftVersion}
	behind := map[string]string{cph02Host: olderKubernetes, driftHost: olderKubernetes}

	return []rolloutDriftTest{
		{
			// The worker is left alone, but the control plane and the other
			// kubelets are upgraded.
			name: "unreachable worker skips its kubelet",
			nodes: &talostest.Nodes{
				Versions: upToDate, KubernetesVersions: behind,
				Workers: map[string]bool{driftHost: true}, Unreachable: map[string]bool{driftHost: true},
			},
			repository: kubernetesDriftRepository(),
			wantSteps: append([]string{start0, applyA, start1, applyB, "drift/b", "drifted/1"},
				kubernetesDriftSteps(3, 8)...),
			wantDrift:   true,
			wantApplied: slices.Repeat([]string{cph02Host}, 5),
		},
		{
			// Kubernetes is only upgraded with the whole control plane.
			name: "unreachable control plane skips Kubernetes",
			nodes: &talostest.Nodes{
				Versions: upToDate, KubernetesVersions: behind,
				Workers: map[string]bool{driftHost: true}, Unreachable: map[string]bool{cph02Host: true},
			},
			repository: kubernetesDriftRepository(),
			wantSteps: append([]string{start0, applyA, driftA, "drifted/0", start1, applyB},
				kubernetesDriftSteps(2, 3, 4, 5, 6, 7, 8, 9)...),
			wantDrift:   true,
			wantApplied: []string{driftHost},
		},
		{
			name:        "unreachable node is skipped",
			nodes:       &talostest.Nodes{Versions: upToDate, Unreachable: map[string]bool{cph02Host: true}},
			wantSteps:   []string{start0, applyA, driftA, "drifted/0", start1, applyB},
			wantDrift:   true,
			wantApplied: []string{driftHost},
		},
		{
			name:      "rejected config fails the rollout",
			nodes:     &talostest.Nodes{Versions: upToDate, Reject: map[string]bool{cph02Host: true}},
			wantSteps: []string{start0, applyA, driftA},
		},
	}
}

func TestRolloutsExecuteDrift(t *testing.T) {
	t.Parallel()

	for _, test := range rolloutDriftTests() {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			repository := test.repository
			if repository == nil {
				repository = driftRepository()
			}

			rollouts := rollout.NewRollouts(rollout.Options{
				Source:       &staticSource{fsys: repository},
				Bundles:      staticBundles{bundles: map[string]string{cph02: newBundle(t)}},
				Dial:         test.nodes.Dialer,
				Kubernetes:   test.nodes.Kubernetes,
				CheckRemoved: test.nodes.CheckRemoved,
				Manifests:    test.nodes.SyncManifests,
				PollInterval: time.Millisecond,
				Logger:       slog.New(slog.DiscardHandler),
			})
			spec := task.TaskSpec{Type: task.TalosRollout, Application: cph02}

			plan, err := rollouts.Plan(t.Context(), spec)
			if err != nil {
				t.Fatal(err)
			}

			ctx := &stepContext{Context: t.Context()}

			err = rollouts.Execute(ctx, spec, plan.Data, stepProgress{ctx: ctx})
			if err == nil {
				t.Fatal("got no error, want the rollout to fail")
			}

			if drift := errors.Is(err, task.ErrDrift); drift != test.wantDrift {
				t.Fatalf("got drift %t, want %t: %v", drift, test.wantDrift, err)
			}

			if test.wantDrift && !errors.Is(err, talos.ErrUnreachable) {
				t.Fatalf("got error %v, want it to wrap %v", err, talos.ErrUnreachable)
			}

			if !slices.Equal(ctx.steps, test.wantSteps) {
				t.Fatalf("got steps %q, want %q", ctx.steps, test.wantSteps)
			}

			if applied := test.nodes.AppliedHosts(); !slices.Equal(applied, test.wantApplied) {
				t.Fatalf("got configs applied to %q, want %q", applied, test.wantApplied)
			}
		})
	}
}
