package talos_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/talos"
	"github.com/nicklasfrahm-dev/platform/pkg/talos/talostest"
)

// olderKubernetes is a version of Kubernetes older than the one of
// upgradeSource, which is talostest.KubernetesVersion.
const olderKubernetes = "v1.37.2"

// kubernetesNodes returns nodes of upgradeSource that run its version of
// Talos and olderKubernetes, of which elk and the last node are workers.
func kubernetesNodes() *talostest.Nodes {
	return &talostest.Nodes{
		Versions: upToDate(),
		KubernetesVersions: map[string]string{
			alpacaHost: olderKubernetes, elkHost: olderKubernetes, lastHost: olderKubernetes,
		},
		Workers: map[string]bool{elkHost: true, lastHost: true},
	}
}

// newKubernetesRollouts returns rollouts of nodes and their Kubernetes API,
// which check every millisecond whether a node is ready, for at most 50ms.
func newKubernetesRollouts(nodes *talostest.Nodes) *talos.Rollouts {
	return &talos.Rollouts{
		Dial: nodes.Dialer, Kubernetes: nodes.Kubernetes, CheckRemoved: nodes.CheckRemoved, Manifests: nodes.SyncManifests,
		PollInterval: time.Millisecond, ReadyTimeout: 50 * time.Millisecond,
	}
}

// kubernetesSource returns upgradeSource, which pins kubernetesVersion.
func kubernetesSource(kubernetesVersion string) fstest.MapFS {
	src := upgradeSource()
	meta := string(src[talos.MetaFile].Data)
	src[talos.MetaFile] = &fstest.MapFile{Data: []byte(strings.Replace(meta,
		"kubernetesVersion: "+talostest.KubernetesVersion, "kubernetesVersion: "+kubernetesVersion, 1))}

	return src
}

// runningVersions returns the versions of the components of Kubernetes that
// the config applied last to the node at host sets, in the order of
// talos.KubernetesComponents, which are empty for the components that the
// node does not run.
func runningVersions(t *testing.T, nodes *talostest.Nodes, host string) []string {
	t.Helper()

	config, ok := nodes.Applied(host)
	if !ok {
		t.Fatalf("got no config applied to %s", host)
	}

	images, err := talos.ConfigImages(config)
	if err != nil {
		t.Fatal(err)
	}

	versions := make([]string, 0, len(talos.KubernetesComponents()))

	for _, component := range talos.KubernetesComponents() {
		image := images.Image(component)
		versions = append(versions, image[strings.LastIndex(image, ":")+1:])
	}

	return versions
}

// kubernetesUpgradeStep upgrades component of node, unless it is empty, and
// the versions of Kubernetes that alpaca and elk run after it.
type kubernetesUpgradeStep struct {
	node       talos.NodeRollout
	component  talos.KubernetesComponent
	wantAlpaca []string
	wantElk    []string
}

// kubernetesUpgradeSteps returns the steps that upgrade Kubernetes on alpaca
// and elk as talosctl upgrade-k8s does: every component on every node that
// runs it before the next, the API server first and the kubelets last.
func kubernetesUpgradeSteps(alpaca, elk talos.NodeRollout) []kubernetesUpgradeStep {
	const newer = talostest.KubernetesVersion

	old := olderKubernetes
	elkOld := []string{"", "", "", old}

	return []kubernetesUpgradeStep{
		// The configs were applied with the images that the nodes run.
		{wantAlpaca: []string{old, old, old, old}, wantElk: elkOld},
		{
			node: alpaca, component: talos.KubeAPIServer,
			wantAlpaca: []string{newer, old, old, old}, wantElk: elkOld,
		},
		{
			node: alpaca, component: talos.KubeControllerManager,
			wantAlpaca: []string{newer, newer, old, old}, wantElk: elkOld,
		},
		{
			node: alpaca, component: talos.KubeScheduler,
			wantAlpaca: []string{newer, newer, newer, old}, wantElk: elkOld,
		},
		{
			node: alpaca, component: talos.Kubelet,
			wantAlpaca: []string{newer, newer, newer, newer}, wantElk: elkOld,
		},
		{
			node: elk, component: talos.Kubelet,
			wantAlpaca: []string{newer, newer, newer, newer}, wantElk: []string{"", "", "", newer},
		},
	}
}

// TestRolloutsUpgradeKubernetes checks that Kubernetes is upgraded as
// talosctl upgrade-k8s does: the configs keep the images that the nodes run,
// and every component is upgraded on every node that runs it before the
// next, the API server first and the kubelets last.
func TestRolloutsUpgradeKubernetes(t *testing.T) {
	t.Parallel()

	nodes := kubernetesNodes()
	rollouts := newKubernetesRollouts(nodes)
	bundle := newTestBundle(t)
	src := upgradeSource()

	plan, err := rollouts.Plan(t.Context(), testCluster, src, bundle)
	if err != nil {
		t.Fatal(err)
	}

	if !plan.KubernetesUpgrade || !slices.Contains(nodes.Calls(), "kubernetes check 1.37->1.37") {
		t.Fatalf("got plan %+v with calls %q, want an upgrade of Kubernetes that was checked", plan, nodes.Calls())
	}

	applyAndPull(t, rollouts, src, bundle, plan)
	assertPulled(t, nodes)

	alpaca, elk := plan.Nodes[0], plan.Nodes[1]

	for _, step := range kubernetesUpgradeSteps(alpaca, elk) {
		step.run(t, rollouts, nodes, src, bundle, plan)
	}

	// The rest of the config is kept, and a step that runs again finds the
	// component upgraded.
	if config, _ := nodes.Applied(elkHost); !strings.Contains(string(config), "hostname: elk.srv.example.com") {
		t.Fatalf("got config %q for elk, want the config of pi5 with its hostname", config)
	}

	applied, err := rollouts.UpgradeKubernetes(t.Context(), src, bundle, plan, alpaca, talos.KubeAPIServer)
	if err != nil || applied {
		t.Fatalf("UpgradeKubernetes() = %t, %v, want the API server up to date", applied, err)
	}

	// The bootstrap manifests are synced last, with server-side apply, as
	// the nodes run Talos 1.14.
	err = rollouts.SyncManifests(t.Context(), src, bundle, plan)
	if err != nil || !slices.Contains(nodes.Calls(), "kubernetes sync manifests with server-side apply") {
		t.Fatalf("SyncManifests() error = %v with calls %q, want the manifests synced with server-side apply", err,
			nodes.Calls())
	}
}

// applyAndPull applies the configs of the nodes of plan and pulls their
// images of Kubernetes, as a rollout does before it upgrades Kubernetes.
func applyAndPull(t *testing.T, rollouts *talos.Rollouts, src fstest.MapFS, bundle []byte, plan talos.RolloutPlan) {
	t.Helper()

	for _, node := range plan.Nodes {
		_, err := rollouts.Apply(t.Context(), src, bundle, plan, node)
		if err != nil {
			t.Fatalf("Apply(%s) error = %v", node.Label(), err)
		}

		err = rollouts.PullImages(t.Context(), src, bundle, plan, node)
		if err != nil {
			t.Fatalf("PullImages(%s) error = %v", node.Label(), err)
		}
	}
}

// run runs the step and checks the versions that alpaca and elk run after
// it.
func (step kubernetesUpgradeStep) run(
	t *testing.T,
	rollouts *talos.Rollouts,
	nodes *talostest.Nodes,
	src fstest.MapFS,
	bundle []byte,
	plan talos.RolloutPlan,
) {
	t.Helper()

	if step.component != "" {
		applied, err := rollouts.UpgradeKubernetes(t.Context(), src, bundle, plan, step.node, step.component)
		if err != nil || !applied {
			t.Fatalf("UpgradeKubernetes(%s, %s) = %t, %v, want the config applied", step.node.Label(),
				step.component, applied, err)
		}
	}

	if got := runningVersions(t, nodes, alpacaHost); !slices.Equal(got, step.wantAlpaca) {
		t.Fatalf("after %s got alpaca running %q, want %q", step.component, got, step.wantAlpaca)
	}

	if got := runningVersions(t, nodes, elkHost); !slices.Equal(got, step.wantElk) {
		t.Fatalf("after %s got elk running %q, want %q", step.component, got, step.wantElk)
	}
}

// assertPulled checks that the images of the static pods were only pulled on
// the control plane and the kubelet on every node.
func assertPulled(t *testing.T, nodes *talostest.Nodes) {
	t.Helper()

	const version = ":" + talostest.KubernetesVersion

	calls := nodes.Calls()

	for _, want := range []string{
		alpacaHost + " pull registry.k8s.io/kube-apiserver" + version,
		alpacaHost + " pull registry.k8s.io/kube-scheduler" + version,
		alpacaHost + " pull ghcr.io/siderolabs/kubelet" + version,
		elkHost + " pull ghcr.io/siderolabs/kubelet" + version,
	} {
		if !slices.Contains(calls, want) {
			t.Fatalf("got calls %q, want %q", calls, want)
		}
	}

	if slices.Contains(calls, elkHost+" pull registry.k8s.io/kube-apiserver"+version) {
		t.Fatalf("got calls %q, want no API server pulled on the worker elk", calls)
	}
}

func TestRolloutsPlanKubernetesRefused(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name              string
		kubernetesVersion string
		running           string
		removed           error
		wantErr           error
		wantMsg           string
	}{
		{
			name:              "unsupported by Talos",
			kubernetesVersion: "v1.38.0",
			running:           talostest.KubernetesVersion,
			wantErr:           talos.ErrKubernetesUnsupported,
			wantMsg:           "alpaca, which runs Talos " + upgradeVersion,
		},
		{
			name:              "minor version skipped",
			kubernetesVersion: talostest.KubernetesVersion,
			running:           "v1.35.4",
			wantErr:           talos.ErrKubernetesUnsupported,
			wantMsg:           "from v1.35.4 to " + talostest.KubernetesVersion + ", upgrade one minor version at a time",
		},
		{
			name:              "removed flag",
			kubernetesVersion: talostest.KubernetesVersion,
			running:           olderKubernetes,
			removed:           fmt.Errorf("%w: kubelet: --removed-flag", talos.ErrKubernetesRemoved),
			wantErr:           talos.ErrKubernetesRemoved,
			wantMsg:           "--removed-flag",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			nodes := kubernetesNodes()
			nodes.KubernetesVersions = map[string]string{alpacaHost: test.running, elkHost: test.running}
			nodes.Removed = test.removed

			_, err := newKubernetesRollouts(nodes).Plan(t.Context(), testCluster,
				kubernetesSource(test.kubernetesVersion), newTestBundle(t))
			if !errors.Is(err, test.wantErr) || !strings.Contains(err.Error(), test.wantMsg) {
				t.Fatalf("Plan() error = %v, want %v with %q", err, test.wantErr, test.wantMsg)
			}

			if applied := nodes.AppliedHosts(); len(applied) != 0 {
				t.Fatalf("got configs applied to %q, want no node touched", applied)
			}
		})
	}
}

func TestRolloutsUpgradeKubernetesNotReady(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		node      func(plan talos.RolloutPlan) talos.NodeRollout
		component talos.KubernetesComponent
		wantMsg   string
	}{
		{
			name:      "static pod",
			node:      func(plan talos.RolloutPlan) talos.NodeRollout { return plan.Nodes[0] },
			component: talos.KubeAPIServer,
			wantMsg:   "kube-apiserver on alpaca: pod is not ready",
		},
		{
			name:      "kubelet",
			node:      func(plan talos.RolloutPlan) talos.NodeRollout { return plan.Nodes[1] },
			component: talos.Kubelet,
			wantMsg:   "kubelet on elk: node is not ready",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			nodes := kubernetesNodes()
			rollouts := newKubernetesRollouts(nodes)
			bundle := newTestBundle(t)

			plan, err := rollouts.Plan(t.Context(), testCluster, upgradeSource(), bundle)
			if err != nil {
				t.Fatal(err)
			}

			nodes.Unready = map[string]bool{alpacaHost: true, elkHost: true}

			applied, err := rollouts.UpgradeKubernetes(t.Context(), upgradeSource(), bundle, plan, test.node(plan),
				test.component)
			if !applied || !errors.Is(err, talos.ErrNotReady) || !strings.Contains(err.Error(), test.wantMsg) {
				t.Fatalf("UpgradeKubernetes() = %t, %v, want the config applied and %v with %q", applied, err,
					talos.ErrNotReady, test.wantMsg)
			}
		})
	}
}
