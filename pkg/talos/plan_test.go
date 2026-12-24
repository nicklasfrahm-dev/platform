package talos_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/talos"
	"github.com/nicklasfrahm-dev/platform/pkg/talos/talostest"
)

const (
	// upgradeVersion is the version of Talos of upgradeSource, which is newer
	// than talostest.Version.
	upgradeVersion = "v1.14.8"
	// newerVersion is newer than upgradeVersion.
	newerVersion = "v1.15.0"
	// cpInstaller is the installer of the control plane of upgradeSource.
	cpInstaller = "factory.example.com/installer/cp:v1.14.8"
	// workerInstaller is the installer of the workers of upgradeSource.
	workerInstaller = "ghcr.io/example/installer/pi5:1.14.8-usb"
	// extensionsSchematic is a schematic of the image factory with
	// extensions, unlike talostest.Schematic.
	extensionsSchematic = "8e8827b5b91420728f8415f3dc200fbf23b425ec07bf27cdc92a676367ee9edf"
	// extensionsInstaller is the installer of the control plane of
	// schematicSource.
	extensionsInstaller = "factory.example.com/metal-installer/" + extensionsSchematic + ":v1.14.8"
	// lastHost is the host of the last node of testCluster, which has no
	// name.
	lastHost = "10.0.0.6"
	// The pools of testCluster and the name of its first node.
	controlPlanePool = "controlplane"
	pi5Pool          = "pi5"
	alpacaName       = "alpaca"
)

// upgradeSource returns rolloutSource with talosVersion upgradeVersion and
// the installers of that version.
func upgradeSource() fstest.MapFS {
	src := rolloutSource()
	src[talos.MetaFile] = &fstest.MapFile{
		Data: []byte(strings.Replace(validMeta, "talosVersion: v1.14.7", "talosVersion: "+upgradeVersion, 1)),
	}
	src["patches/10-role-cp-install.yaml"] = &fstest.MapFile{Data: installerPatch(cpInstaller)}
	src["patches/10-role-worker-install.yaml"] = &fstest.MapFile{Data: installerPatch(workerInstaller)}

	return src
}

// installerPatch returns a patch that installs image.
func installerPatch(image string) []byte {
	return []byte("apiVersion: v1alpha1\nkind: UnattendedInstallConfig\ninstaller:\n  image: " + image + "\n")
}

// schematicSource returns upgradeSource, whose control plane installs
// extensionsInstaller.
func schematicSource() fstest.MapFS {
	src := upgradeSource()
	src["patches/10-role-cp-install.yaml"] = &fstest.MapFile{Data: installerPatch(extensionsInstaller)}

	return src
}

// upToDate are the versions of nodes that run the version of upgradeSource.
func upToDate() map[string]string {
	return map[string]string{alpacaHost: upgradeVersion, elkHost: upgradeVersion, lastHost: upgradeVersion}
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

func TestInstallerImage(t *testing.T) {
	t.Parallel()

	cls, err := talos.LoadFS(upgradeSource(), testCluster)
	if err != nil {
		t.Fatal(err)
	}

	bundle, err := talos.ParseSecretBundle(newTestBundle(t))
	if err != nil {
		t.Fatal(err)
	}

	configs, err := talos.Generate(cls, bundle)
	if err != nil {
		t.Fatal(err)
	}

	for _, pool := range cls.Meta.Pools {
		want := workerInstaller
		if pool.Role == talos.RoleControlPlane {
			want = cpInstaller
		}

		image, err := talos.InstallerImage(configs.Pools[pool.Name])
		if err != nil || image != want {
			t.Fatalf("InstallerImage() of pool %s = %q, %v, want %q", pool.Name, image, err, want)
		}
	}
}

// TestInstallerImageV1Alpha1 checks the configs of older versions of Talos,
// which install with .machine.install.
func TestInstallerImageV1Alpha1(t *testing.T) {
	t.Parallel()

	image, err := talos.InstallerImage([]byte("version: v1alpha1\nmachine:\n  install:\n    image: " + cpInstaller + "\n"))
	if err != nil || image != cpInstaller {
		t.Fatalf("InstallerImage() of .machine.install = %q, %v, want %q", image, err, cpInstaller)
	}

	for _, config := range []string{"machine: [\n", "version: v1alpha1\nmachine: {}\n"} {
		_, err = talos.InstallerImage([]byte(config))
		if err == nil {
			t.Fatalf("InstallerImage(%q) succeeded, want an error", config)
		}
	}
}

func TestInstallerSchematic(t *testing.T) {
	t.Parallel()

	digest := "@sha256:" + strings.Repeat("0", 64)
	tests := []struct {
		image, want string
	}{
		{image: "factory.talos.dev/metal-installer/" + extensionsSchematic + ":v1.14.8", want: extensionsSchematic},
		{image: "factory.talos.dev/installer/" + extensionsSchematic + ":v1.14.8", want: extensionsSchematic},
		{image: "factory.talos.dev/installer-secureboot/" + extensionsSchematic + ":v1.14.8", want: extensionsSchematic},
		{image: "localhost:5000/installer/" + extensionsSchematic + ":v1.14.8", want: extensionsSchematic},
		{image: "factory.talos.dev/installer/" + extensionsSchematic + digest, want: extensionsSchematic},
		{image: "factory.talos.dev/installer/" + extensionsSchematic, want: extensionsSchematic},
		{image: cpInstaller},
		{image: workerInstaller},
		{image: "ghcr.io/siderolabs/installer:v1.14.8"},
		{image: "factory.talos.dev/image/" + extensionsSchematic + ":v1.14.8"},
		{image: "factory.talos.dev/installer/" + extensionsSchematic[:63] + ":v1.14.8"},
		{image: ""},
	}

	for _, test := range tests {
		if got := talos.InstallerSchematic(test.image); got != test.want {
			t.Errorf("InstallerSchematic(%q) = %q, want %q", test.image, got, test.want)
		}
	}
}

func TestBehind(t *testing.T) {
	t.Parallel()

	tests := []struct {
		running, target string
		behind, same    bool
	}{
		{running: talostest.Version, target: upgradeVersion, behind: true},
		{running: "v1.13.9", target: "1.14.0", behind: true},
		{running: upgradeVersion, target: upgradeVersion, same: true},
		{running: "1.14.8", target: upgradeVersion, same: true},
		{running: newerVersion, target: upgradeVersion},
		{running: "", target: upgradeVersion},
		{running: "v1.14.7", target: "latest"},
	}

	for _, test := range tests {
		if got := talos.Behind(test.running, test.target); got != test.behind {
			t.Errorf("Behind(%q, %q) = %t, want %t", test.running, test.target, got, test.behind)
		}

		if got := talos.SameVersion(test.running, test.target); got != test.same {
			t.Errorf("SameVersion(%q, %q) = %t, want %t", test.running, test.target, got, test.same)
		}
	}
}

// planTest is the plan of the rollout of the nodes of src, or of
// upgradeSource if nil.
type planTest struct {
	name       string
	nodes      *talostest.Nodes
	src        fstest.MapFS
	wantImages map[string]string
	wantErr    error
}

func planTests() []planTest {
	unpinned := upgradeSource()
	unpinned[talos.MetaFile] = &fstest.MapFile{Data: []byte(strings.Replace(validMeta, "talosVersion: v1.14.7\n", "", 1))}
	untagged := upgradeSource()
	untagged["patches/10-role-worker-install.yaml"] = &fstest.MapFile{
		Data: installerPatch("ghcr.io/example/pi5@sha256:" + strings.Repeat("0", 64)),
	}

	return []planTest{
		{
			name:       "all behind",
			nodes:      &talostest.Nodes{},
			wantImages: map[string]string{alpacaHost: cpInstaller, elkHost: workerInstaller, lastHost: workerInstaller},
		},
		{
			// elk runs a newer version, which is never downgraded.
			name:       "newer node",
			nodes:      &talostest.Nodes{Versions: map[string]string{elkHost: newerVersion}},
			wantImages: map[string]string{alpacaHost: cpInstaller, lastHost: workerInstaller},
		},
		{
			// Nodes that do not respond, such as new nodes in maintenance
			// mode, are only applied.
			name:       "nodes down",
			nodes:      &talostest.Nodes{Down: 3},
			wantImages: map[string]string{},
		},
		{
			name:       "up to date",
			nodes:      &talostest.Nodes{Versions: upToDate()},
			wantImages: map[string]string{},
		},
		{
			// alpaca runs the version from another schematic than its
			// installer, such as one without its extensions. The workers'
			// installer is not built by the image factory.
			name:       "other schematic",
			nodes:      &talostest.Nodes{Versions: upToDate()},
			src:        schematicSource(),
			wantImages: map[string]string{alpacaHost: extensionsInstaller},
		},
		{
			name: "same schematic",
			nodes: &talostest.Nodes{
				Versions: upToDate(), Schematics: map[string]string{alpacaHost: extensionsSchematic},
			},
			src:        schematicSource(),
			wantImages: map[string]string{},
		},
		{name: "no talosVersion", nodes: &talostest.Nodes{}, src: unpinned, wantImages: map[string]string{}},
		{name: "installer not tagged", nodes: &talostest.Nodes{}, src: untagged, wantErr: talos.ErrInstallerVersion},
	}
}

func TestRolloutsPlan(t *testing.T) {
	t.Parallel()

	for _, test := range planTests() {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			src := test.src
			if src == nil {
				src = upgradeSource()
			}

			plan, err := (&talos.Rollouts{Dial: test.nodes.Dialer}).Plan(t.Context(), testCluster, src, newTestBundle(t))
			if !errors.Is(err, test.wantErr) || (test.wantErr == nil && err != nil) {
				t.Fatalf("Plan() error = %v, want %v", err, test.wantErr)
			}

			if test.wantErr == nil {
				test.assertPlan(t, plan)
			}
		})
	}
}

// assertPlan checks that plan rolls out all nodes, upgrading those with
// images, and that planning upgraded none.
func (test planTest) assertPlan(t *testing.T, plan talos.RolloutPlan) {
	t.Helper()

	images := make(map[string]string, len(plan.Nodes))

	for _, node := range plan.Nodes {
		if node.Upgrade() {
			images[node.Host] = node.Image
		}
	}

	if len(plan.Nodes) != 3 || !reflect.DeepEqual(images, test.wantImages) {
		t.Fatalf("got nodes %+v, want all nodes with images %v", plan.Nodes, test.wantImages)
	}

	if got := upgradeCalls(test.nodes); len(got) != 0 {
		t.Fatalf("got upgrades %q while planning, want none", got)
	}
}

func TestRolloutsPlanOrder(t *testing.T) {
	t.Parallel()

	// The workers are listed first, but the control plane is rolled out
	// first, so that no kubelet is newer than the API server.
	workersFirst := upgradeSource()
	workersFirst[talos.MetaFile] = &fstest.MapFile{Data: []byte(`
name: cph99
endpoint: https://cph99.example.com:6443
domain: example.com
kubernetesVersion: v1.37.3
talosVersion: v1.14.8
pools:
  - name: pi5
    role: worker
    nodes:
      - name: elk
        host: 10.0.0.5
  - name: controlplane
    role: controlplane
    nodes:
      - name: alpaca
        host: 10.0.0.1
`)}

	nodes := &talostest.Nodes{}

	plan, err := (&talos.Rollouts{Dial: nodes.Dialer}).Plan(t.Context(), testCluster, workersFirst, newTestBundle(t))
	if err != nil {
		t.Fatal(err)
	}

	want := talos.RolloutPlan{
		Cluster: testCluster, TalosVersion: upgradeVersion, KubernetesVersion: "v1.37.3",
		Nodes: []talos.NodeRollout{
			{
				Pool: controlPlanePool, Name: alpacaName, Host: alpacaHost, ControlPlane: true, From: talostest.Version,
				KubernetesFrom: talostest.KubernetesVersion, Image: cpInstaller,
			},
			{
				Pool: pi5Pool, Name: "elk", Host: elkHost, From: talostest.Version,
				KubernetesFrom: talostest.KubernetesVersion, Image: workerInstaller,
			},
		},
	}
	if !reflect.DeepEqual(plan, want) {
		t.Fatalf("Plan() = %+v, want %+v", plan, want)
	}
}

func TestRolloutPlanUpgrades(t *testing.T) {
	t.Parallel()

	// A patch of talostest.KubernetesVersion, which Talos 1.14 supports.
	const kubernetesVersion = "v1.37.4"

	tests := []struct {
		name           string
		nodes          *talostest.Nodes
		wantTalos      bool
		wantKubernetes bool
	}{
		{name: "talos", nodes: &talostest.Nodes{
			KubernetesVersions: map[string]string{alpacaHost: kubernetesVersion},
		}, wantTalos: true},
		{name: "kubernetes", nodes: &talostest.Nodes{
			Versions: map[string]string{alpacaHost: upgradeVersion},
		}, wantKubernetes: true},
		{name: "config", nodes: &talostest.Nodes{
			Versions:           map[string]string{alpacaHost: upgradeVersion},
			KubernetesVersions: map[string]string{alpacaHost: kubernetesVersion},
		}},
		// A node that does not respond is only applied.
		{name: "node down", nodes: &talostest.Nodes{Down: 1}},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			src := upgradeSource()
			src[talos.MetaFile] = &fstest.MapFile{Data: []byte(`
name: cph99
endpoint: https://cph99.example.com:6443
kubernetesVersion: ` + kubernetesVersion + `
talosVersion: ` + upgradeVersion + `
pools:
  - name: controlplane
    role: controlplane
    nodes:
      - name: alpaca
        host: ` + alpacaHost + `
`)}

			rollouts := &talos.Rollouts{
				Dial: testCase.nodes.Dialer, Kubernetes: testCase.nodes.Kubernetes, CheckRemoved: testCase.nodes.CheckRemoved,
			}

			plan, err := rollouts.Plan(t.Context(), testCluster, src, newTestBundle(t))
			if err != nil {
				t.Fatal(err)
			}

			if got := plan.UpgradesTalos(); got != testCase.wantTalos {
				t.Errorf("UpgradesTalos() = %v, want %v", got, testCase.wantTalos)
			}

			if got := plan.UpgradesKubernetes(); got != testCase.wantKubernetes || plan.KubernetesUpgrade != got {
				t.Errorf("UpgradesKubernetes() = %v with KubernetesUpgrade %v, want %v", got, plan.KubernetesUpgrade,
					testCase.wantKubernetes)
			}
		})
	}
}

// newTestRollouts returns rollouts of nodes that check every millisecond
// whether a node is ready, for at most 50ms, with the plan of upgradeSource.
func newTestRollouts(t *testing.T, nodes *talostest.Nodes) (*talos.Rollouts, talos.RolloutPlan, []byte) {
	t.Helper()

	rollouts := &talos.Rollouts{Dial: nodes.Dialer, PollInterval: time.Millisecond, ReadyTimeout: 50 * time.Millisecond}
	bundle := newTestBundle(t)

	plan, err := rollouts.Plan(t.Context(), testCluster, upgradeSource(), bundle)
	if err != nil {
		t.Fatal(err)
	}

	return rollouts, plan, bundle
}

func TestRolloutsNode(t *testing.T) {
	t.Parallel()

	nodes := &talostest.Nodes{}
	rollouts, plan, bundle := newTestRollouts(t, nodes)
	elk := plan.Nodes[1]

	// The fake nodes upgrade instantly, so the second step finds the node
	// upgraded, as a step that runs again does.
	for _, want := range []bool{true, false} {
		upgraded, err := rollouts.Upgrade(t.Context(), upgradeSource(), bundle, plan, elk)
		if err != nil || upgraded != want {
			t.Fatalf("Upgrade() = %t, %v, want %t", upgraded, err, want)
		}
	}

	err := rollouts.WaitUpgraded(t.Context(), upgradeSource(), bundle, plan, elk)
	if err != nil {
		t.Fatalf("WaitUpgraded() error = %v", err)
	}

	maintenance, err := rollouts.Apply(t.Context(), upgradeSource(), bundle, plan, elk)
	if err != nil || maintenance {
		t.Fatalf("Apply() = %t, %v, want the config applied", maintenance, err)
	}

	if got, want := upgradeCalls(nodes), []string{elkHost + " upgrade " + workerInstaller}; !slices.Equal(got, want) {
		t.Fatalf("got upgrades %q, want %q", got, want)
	}

	config, _ := nodes.Applied(elkHost)
	if !strings.Contains(string(config), "hostname: elk.srv.example.com") || !strings.Contains(string(config), "vm.pool") {
		t.Fatalf("got config %q for elk, want the config of pi5 with its hostname", config)
	}
}

func TestRolloutsApplyMaintenance(t *testing.T) {
	t.Parallel()

	nodes := &talostest.Nodes{}
	rollouts, plan, bundle := newTestRollouts(t, nodes)
	nodes.Maintenance = map[string]bool{lastHost: true}

	maintenance, err := rollouts.Apply(t.Context(), upgradeSource(), bundle, plan, plan.Nodes[2])
	if err != nil || !maintenance {
		t.Fatalf("Apply() = %t, %v, want the config applied in maintenance mode", maintenance, err)
	}
}

func TestRolloutsUpgradeFails(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		script  func(nodes *talostest.Nodes)
		node    func(plan talos.RolloutPlan) talos.NodeRollout
		wantErr error
		wantMsg string
	}{
		{
			// Nodes are only upgraded while the cluster is healthy.
			name:    "other node not ready",
			script:  func(nodes *talostest.Nodes) { nodes.Unready = map[string]bool{elkHost: true} },
			node:    func(plan talos.RolloutPlan) talos.NodeRollout { return plan.Nodes[0] },
			wantErr: talos.ErrNotReady,
			wantMsg: "waiting for elk before upgrading alpaca",
		},
		{
			name:    "upgrade rejected",
			script:  func(nodes *talostest.Nodes) { nodes.Reject = map[string]bool{alpacaHost: true} },
			node:    func(plan talos.RolloutPlan) talos.NodeRollout { return plan.Nodes[0] },
			wantErr: talostest.ErrRejected,
		},
		{
			name:   "node removed",
			script: func(*talostest.Nodes) {},
			node: func(talos.RolloutPlan) talos.NodeRollout {
				return talos.NodeRollout{Name: "gone", Host: "10.0.0.9", Image: cpInstaller}
			},
			wantErr: talos.ErrUnknownNode,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			nodes := &talostest.Nodes{}
			rollouts, plan, bundle := newTestRollouts(t, nodes)
			test.script(nodes)

			_, err := rollouts.Upgrade(t.Context(), upgradeSource(), bundle, plan, test.node(plan))
			if !errors.Is(err, test.wantErr) || !strings.Contains(err.Error(), test.wantMsg) {
				t.Fatalf("Upgrade() error = %v, want %v with %q", err, test.wantErr, test.wantMsg)
			}
		})
	}
}

func TestRolloutsWaitUpgradedStuck(t *testing.T) {
	t.Parallel()

	nodes := &talostest.Nodes{Stuck: map[string]bool{alpacaHost: true}}
	rollouts, plan, bundle := newTestRollouts(t, nodes)

	upgraded, err := rollouts.Upgrade(t.Context(), upgradeSource(), bundle, plan, plan.Nodes[0])
	if err != nil || !upgraded {
		t.Fatalf("Upgrade() = %t, %v, want alpaca told to upgrade", upgraded, err)
	}

	err = rollouts.WaitUpgraded(t.Context(), upgradeSource(), bundle, plan, plan.Nodes[0])
	if !errors.Is(err, talos.ErrNotReady) ||
		!strings.Contains(err.Error(), "runs Talos "+talostest.Version+", want "+upgradeVersion) {
		t.Fatalf("WaitUpgraded() error = %v, want alpaca still running %s", err, talostest.Version)
	}
}

// upgradeSchematic plans the rollout of schematicSource to nodes, which run
// its version, and tells alpaca to upgrade, as it runs another schematic than
// its installer. It returns the rollouts, the plan, alpaca and the bundle.
func upgradeSchematic(
	t *testing.T, nodes *talostest.Nodes,
) (*talos.Rollouts, talos.RolloutPlan, talos.NodeRollout, []byte) {
	t.Helper()

	rollouts := &talos.Rollouts{Dial: nodes.Dialer, PollInterval: time.Millisecond, ReadyTimeout: 50 * time.Millisecond}
	bundle := newTestBundle(t)

	plan, err := rollouts.Plan(t.Context(), testCluster, schematicSource(), bundle)
	if err != nil {
		t.Fatal(err)
	}

	alpaca := plan.Nodes[0]

	upgraded, err := rollouts.Upgrade(t.Context(), schematicSource(), bundle, plan, alpaca)
	if err != nil || !upgraded {
		t.Fatalf("Upgrade() = %t, %v, want alpaca told to upgrade", upgraded, err)
	}

	want := []string{alpacaHost + " upgrade " + extensionsInstaller}
	if got := upgradeCalls(nodes); !slices.Equal(got, want) {
		t.Fatalf("got upgrades %q, want %q", got, want)
	}

	return rollouts, plan, alpaca, bundle
}

// TestRolloutsSchematicUpgrade checks that a node that runs the version of
// its cluster from another schematic is upgraded to the same version, and is
// not told again once it runs the schematic of its installer.
func TestRolloutsSchematicUpgrade(t *testing.T) {
	t.Parallel()

	nodes := &talostest.Nodes{Versions: upToDate()}
	rollouts, plan, alpaca, bundle := upgradeSchematic(t, nodes)

	err := rollouts.WaitUpgraded(t.Context(), schematicSource(), bundle, plan, alpaca)
	if err != nil {
		t.Fatalf("WaitUpgraded() error = %v", err)
	}

	upgraded, err := rollouts.Upgrade(t.Context(), schematicSource(), bundle, plan, alpaca)
	if err != nil || upgraded {
		t.Fatalf("Upgrade() = %t, %v, want alpaca up to date", upgraded, err)
	}
}

// TestRolloutsWaitSchematicStuck checks that a node upgraded to the version
// it runs is awaited until it runs the schematic of its installer, not just
// the version, which it runs before it rebooted already.
func TestRolloutsWaitSchematicStuck(t *testing.T) {
	t.Parallel()

	nodes := &talostest.Nodes{Versions: upToDate(), Stuck: map[string]bool{alpacaHost: true}}
	rollouts, plan, alpaca, bundle := upgradeSchematic(t, nodes)

	err := rollouts.WaitUpgraded(t.Context(), schematicSource(), bundle, plan, alpaca)
	if want := `runs Talos schematic "` + talostest.Schematic + `"`; !errors.Is(err, talos.ErrNotReady) ||
		!strings.Contains(err.Error(), want) {
		t.Fatalf("WaitUpgraded() error = %v, want %v with %q", err, talos.ErrNotReady, want)
	}
}
