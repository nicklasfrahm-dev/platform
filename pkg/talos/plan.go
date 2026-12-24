package talos

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"golang.org/x/mod/semver"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
)

var (
	// ErrInstallerVersion is returned if the installer image of a node is
	// not tagged with the version of Talos of its cluster, as upgrading to
	// it would not make the node run that version.
	ErrInstallerVersion = errors.New("installer image is not tagged with talosVersion")
	// ErrUnknownNode is returned if a planned node is no longer a node of its
	// cluster.
	ErrUnknownNode = errors.New("node is not in the cluster")

	errNoInstaller = errors.New("config sets no installer image")
)

// RolloutPlan is the plan of the rollout of a cluster: its nodes in the order
// they are rolled out, the pools of the control plane first, so that no
// kubelet is newer than the API server. Every node gets the config of the
// served commit, after it was upgraded to the version of Talos of the
// cluster if it runs an older one, or that version from another schematic
// than its installer, such as one with other extensions. If the plan
// upgrades Kubernetes, the configs keep the images of Kubernetes that the
// nodes run, which are then upgraded one component after another before the
// bootstrap manifests are synced, as talosctl upgrade-k8s does. It is
// recorded, so it holds no secrets.
type RolloutPlan struct {
	// Cluster is the name of the cluster.
	Cluster string `json:"cluster"`
	// TalosVersion is the version of Talos that the cluster pins, if any.
	TalosVersion string `json:"talosVersion,omitempty"`
	// KubernetesVersion is the version of Kubernetes that the cluster pins,
	// if any.
	KubernetesVersion string `json:"kubernetesVersion,omitempty"`
	// KubernetesUpgrade reports that the version of Kubernetes is upgraded
	// one component after another once the configs were applied, see
	// UpgradeKubernetes. Plans recorded without it applied the version of
	// Kubernetes with the configs.
	KubernetesUpgrade bool `json:"kubernetesUpgrade,omitempty"`
	// Nodes are the nodes to roll out, in order.
	Nodes []NodeRollout `json:"nodes"`
}

// NodeRollout is the planned rollout of a node.
type NodeRollout struct {
	Pool string `json:"pool"`
	Name string `json:"name,omitempty"`
	Host string `json:"host"`
	// ControlPlane reports that the node is in a pool of the control plane,
	// which runs the static pods of Kubernetes.
	ControlPlane bool `json:"controlPlane,omitempty"`
	// From is the version of Talos that the node ran when it was planned, or
	// empty if it did not respond, such as a new node in maintenance mode.
	From string `json:"from,omitempty"`
	// KubernetesFrom is the version of Kubernetes that the kubelet of the
	// node ran when it was planned, or empty if it is unknown, such as for a
	// node that did not respond or a cluster that pins no version.
	KubernetesFrom string `json:"kubernetesFrom,omitempty"`
	// Image is the installer that the node is upgraded with before its config
	// is applied, from its config, or empty if it is not upgraded.
	Image string `json:"image,omitempty"`
}

// Label names the node by its name, or by its host if it has none.
func (n NodeRollout) Label() string {
	return cmp.Or(n.Name, n.Host)
}

// Upgrade reports whether the node is upgraded before its config is applied.
func (n NodeRollout) Upgrade() bool {
	return n.Image != ""
}

// UpgradesTalos reports whether the rollout upgrades the Talos of any node.
func (p RolloutPlan) UpgradesTalos() bool {
	return slices.ContainsFunc(p.Nodes, NodeRollout.Upgrade)
}

// UpgradesKubernetes reports whether the config of the rollout changes the
// version of Kubernetes of any node, which runs another one than the cluster
// pins.
func (p RolloutPlan) UpgradesKubernetes() bool {
	return slices.ContainsFunc(p.Nodes, func(node NodeRollout) bool {
		return node.KubernetesFrom != "" && p.KubernetesVersion != "" &&
			strings.TrimPrefix(node.KubernetesFrom, "v") != strings.TrimPrefix(p.KubernetesVersion, "v")
	})
}

// Rollouts plans and runs the rollouts of clusters, one node after another:
// Upgrade tells a node that runs an older version of Talos to upgrade once
// all nodes of the cluster are ready, WaitUpgraded waits until it runs the
// new version and is ready again, and Apply applies its config and waits
// until it is ready. The node upgrades itself: it drains itself, installs the
// image and reboots, also if the process that told it to stops. All of them
// are idempotent, so that they can run again, such as in a workflow that was
// resumed on another host. The configs and the talosconfig are generated
// again with the secret bundle every time, as they must not be recorded.
type Rollouts struct {
	// Dial returns the dialer of the nodes of a cluster with its
	// talosconfig. It defaults to a ClientDialer.
	Dial func(talosconfig *clientconfig.Config) Dialer
	// PollInterval is how often a node is checked until it is ready, or the
	// default of Applier if zero.
	PollInterval time.Duration
	// ReadyTimeout bounds how long Upgrade waits until all nodes are ready,
	// and WaitUpgraded, Apply and UpgradeKubernetes wait until a node is, or
	// ReadyTimeout of the package if zero.
	ReadyTimeout time.Duration
	// Kubernetes connects to the Kubernetes API of a cluster, which
	// UpgradeKubernetes waits for components with. It defaults to
	// kubernetes.NewForConfig.
	Kubernetes func(config *rest.Config) (kubernetes.Interface, error)
	// CheckRemoved checks a cluster before Kubernetes is upgraded. It
	// defaults to CheckRemoved of the package.
	CheckRemoved func(ctx context.Context, checks KubernetesChecks) error
	// Manifests syncs the bootstrap manifests of a cluster once Kubernetes
	// was upgraded. It defaults to SyncManifests of the package.
	Manifests func(ctx context.Context, sync ManifestSync) error
}

// Plan plans the rollout of the cluster called name, whose directory src
// contains its meta.yaml and patches/, with secretBundle. Nodes that respond
// with an older version of Talos than the cluster pins, or with that version
// from another schematic than the installer of their config, are upgraded
// with that installer, which must be tagged with that version. Nodes that run
// a newer version are never downgraded. A plan that upgrades Kubernetes is
// checked first, see checkKubernetes, and fails with an error that wraps
// ErrKubernetesUnsupported or ErrKubernetesRemoved if it cannot be.
func (r *Rollouts) Plan(ctx context.Context, name string, src fs.FS, secretBundle []byte) (RolloutPlan, error) {
	cls, configs, err := generateRollout(name, src, secretBundle)
	if err != nil {
		return RolloutPlan{}, err
	}

	plan := RolloutPlan{
		Cluster:           name,
		TalosVersion:      cls.Meta.TalosVersion,
		KubernetesVersion: cls.Meta.KubernetesVersion,
	}
	applier := r.applier(configs)

	for _, pool := range controlPlaneFirst(cls.Meta.Pools) {
		for _, node := range pool.Nodes {
			rollout := NodeRollout{
				Pool: pool.Name, Name: node.Name, Host: node.Host, ControlPlane: pool.Role == RoleControlPlane,
			}

			// A node that does not respond is only applied, which installs
			// a new node in maintenance mode.
			rollout.From, _ = applier.Version(ctx, node.Host)

			// A kubelet whose version is unknown is not counted as upgraded.
			if rollout.From != "" && plan.KubernetesVersion != "" {
				rollout.KubernetesFrom, _ = applier.KubernetesVersion(ctx, node.Host)
			}

			rollout.Image, err = upgradeImage(ctx, applier,
				NodeConfig(configs.Pools[pool.Name], cls.Hostname(node)), node.Host, rollout.From, plan.TalosVersion)
			if err != nil {
				return RolloutPlan{}, fmt.Errorf("failed to plan upgrade of %s: %w", nodeLabel(node), err)
			}

			plan.Nodes = append(plan.Nodes, rollout)
		}
	}

	plan.KubernetesUpgrade = plan.UpgradesKubernetes()
	if plan.KubernetesUpgrade {
		err = r.checkKubernetes(ctx, cls, configs, plan)
		if err != nil {
			return RolloutPlan{}, err
		}
	}

	return plan, nil
}

// controlPlaneFirst returns pools with the pools of the control plane first,
// keeping their order otherwise.
func controlPlaneFirst(pools []cluster.MetaPool) []cluster.MetaPool {
	ordered := slices.Clone(pools)

	slices.SortStableFunc(ordered, func(a, b cluster.MetaPool) int {
		return cmp.Compare(rolloutOrder(a), rolloutOrder(b))
	})

	return ordered
}

func rolloutOrder(pool cluster.MetaPool) int {
	if pool.Role == RoleControlPlane {
		return 0
	}

	return 1
}

// Upgrade tells the planned node to upgrade with its image, once all nodes
// of the cluster in src are ready, unless the node already runs the version
// of plan from the schematic of its image. It reports whether the node was
// told to upgrade. Telling a node again while it upgrades is harmless, as
// Talos runs one upgrade at a time.
func (r *Rollouts) Upgrade(
	ctx context.Context,
	src fs.FS,
	secretBundle []byte,
	plan RolloutPlan,
	node NodeRollout,
) (bool, error) {
	member, err := r.member(plan, src, secretBundle, node)
	if err != nil {
		return false, err
	}

	applier := r.applier(member.configs)

	waitCtx, cancel := context.WithTimeout(ctx, r.readyTimeout())
	defer cancel()

	for _, pool := range member.cls.Meta.Pools {
		for _, other := range pool.Nodes {
			err := applier.waitFor(waitCtx, other.Host, ready)
			if err != nil {
				return false, fmt.Errorf("waiting for %s before upgrading %s: %w", nodeLabel(other), node.Label(), err)
			}
		}
	}

	running, err := applier.Version(ctx, node.Host)
	if err != nil {
		return false, err
	}

	upgrade, err := outdated(ctx, applier, node.Host, running, plan.TalosVersion, node.Image)
	if err != nil || !upgrade {
		return false, err
	}

	err = applier.Upgrade(ctx, node.Host, node.Image)
	if err != nil {
		return false, err
	}

	return true, nil
}

// WaitUpgraded waits until the planned node runs the version of Talos of
// plan from the schematic of its image and is ready.
func (r *Rollouts) WaitUpgraded(
	ctx context.Context,
	src fs.FS,
	secretBundle []byte,
	plan RolloutPlan,
	node NodeRollout,
) error {
	member, err := r.member(plan, src, secretBundle, node)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, r.readyTimeout())
	defer cancel()

	return r.applier(member.configs).WaitInstalled(ctx, node.Host, plan.TalosVersion, node.Image)
}

// Apply applies the config of the planned node in src to it and waits until
// it is ready again. If the plan upgrades Kubernetes, the config keeps the
// images of Kubernetes that the node runs, which UpgradeKubernetes upgrades,
// unless the node does not respond with them, such as a new node. It reports
// whether the config was applied in maintenance mode, which installs a new
// node.
func (r *Rollouts) Apply(
	ctx context.Context,
	src fs.FS,
	secretBundle []byte,
	plan RolloutPlan,
	node NodeRollout,
) (bool, error) {
	member, err := r.member(plan, src, secretBundle, node)
	if err != nil {
		return false, err
	}

	applier := r.applier(member.configs)

	// The pool of the node in src, which may have changed since the plan.
	config := NodeConfig(member.configs.Pools[member.pool], member.cls.Hostname(member.node))

	if plan.KubernetesUpgrade {
		config, err = keepKubernetes(ctx, applier, node, config)
		if err != nil {
			return false, err
		}
	}

	maintenance, err := applier.Apply(ctx, node.Host, config)
	if err != nil {
		return false, err
	}

	ctx, cancel := context.WithTimeout(ctx, r.readyTimeout())
	defer cancel()

	return maintenance, applier.WaitReady(ctx, node.Host)
}

// keepKubernetes returns config with the images of Kubernetes that the
// planned node runs. A node that did not respond when planned and does not
// respond with them now, such as a new node in maintenance mode, gets config.
func keepKubernetes(ctx context.Context, applier *Applier, node NodeRollout, config []byte) ([]byte, error) {
	running, err := applier.KubernetesImages(ctx, node.Host)
	if err != nil && node.From == "" {
		return config, nil
	}

	if err != nil {
		return nil, reachable(fmt.Errorf("failed to get images of Kubernetes of %s: %w", node.Label(), err))
	}

	return pinImages(config, running, "")
}

// clusterNode is a planned node as a node of its cluster in src.
type clusterNode struct {
	cls     *Cluster
	configs *Configs
	// pool is the pool of the node in src, which may differ from the plan.
	pool string
	node cluster.MetaNode
}

// member loads the cluster of plan from src with its configs and returns the
// planned node as a node of the cluster.
func (r *Rollouts) member(plan RolloutPlan, src fs.FS, secretBundle []byte, node NodeRollout) (clusterNode, error) {
	cls, configs, err := generateRollout(plan.Cluster, src, secretBundle)
	if err != nil {
		return clusterNode{}, err
	}

	for _, pool := range cls.Meta.Pools {
		for _, member := range pool.Nodes {
			if member.Host == node.Host {
				return clusterNode{cls: cls, configs: configs, pool: pool.Name, node: member}, nil
			}
		}
	}

	return clusterNode{}, fmt.Errorf("%w %s: %s", ErrUnknownNode, plan.Cluster, node.Label())
}

func (r *Rollouts) applier(configs *Configs) *Applier {
	dial := r.Dial
	if dial == nil {
		dial = func(talosconfig *clientconfig.Config) Dialer { return ClientDialer{Config: talosconfig} }
	}

	return &Applier{Dialer: dial(configs.Talosconfig), PollInterval: r.PollInterval}
}

func (r *Rollouts) readyTimeout() time.Duration {
	return cmp.Or(r.ReadyTimeout, ReadyTimeout)
}

// upgradeImage returns the installer image of config that the node at host,
// which runs the version of Talos running, is upgraded with to run target
// before config is applied, or empty if it is not upgraded, see outdated. A
// node that did not respond is not upgraded. The image must be tagged with
// target.
func upgradeImage(ctx context.Context, applier *Applier, config []byte, host, running, target string) (string, error) {
	if running == "" {
		return "", nil
	}

	image, err := InstallerImage(config)
	if errors.Is(err, errNoInstaller) && !Behind(running, target) {
		return "", nil
	}

	if err != nil {
		return "", err
	}

	upgrade, err := outdated(ctx, applier, host, running, target, image)
	if err != nil || !upgrade {
		return "", err
	}

	if !taggedWith(image, target) {
		return "", fmt.Errorf("%w %s: %s", ErrInstallerVersion, target, image)
	}

	return image, nil
}

// outdated reports whether the node at host, which runs the version of Talos
// running, must be upgraded with image to run target: if it runs an older
// version, or target from another schematic of the image factory than image,
// such as one with other extensions. Nodes that run a newer version are never
// downgraded.
func outdated(ctx context.Context, applier *Applier, host, running, target, image string) (bool, error) {
	if Behind(running, target) {
		return true, nil
	}

	want := InstallerSchematic(image)
	if want == "" || running == "" || !SameVersion(running, target) {
		return false, nil
	}

	schematic, err := applier.Schematic(ctx, host)
	if err != nil {
		return false, err
	}

	return schematic != want, nil
}

// InstallerSchematic returns the schematic of an installer image of the
// image factory, such as factory.talos.dev/metal-installer/<schematic>:v1.14.8,
// or empty for other images.
func InstallerSchematic(image string) string {
	image, _, _ = strings.Cut(image, "@")

	if colon := strings.LastIndex(image, ":"); colon >= 0 && !strings.Contains(image[colon:], "/") {
		image = image[:colon]
	}

	elements := strings.Split(image, "/")
	if len(elements) < 3 { //nolint:mnd // The registry, the installer and the schematic.
		return ""
	}

	repository, schematic := elements[len(elements)-2], elements[len(elements)-1]
	if !strings.Contains(repository, "installer") || !isSchematic(schematic) {
		return ""
	}

	return schematic
}

// isSchematic reports whether id is the ID of a schematic, which is the hex
// encoded SHA-256 of its definition.
func isSchematic(id string) bool {
	_, err := hex.DecodeString(id)

	return err == nil && len(id) == hex.EncodedLen(sha256.Size)
}

// InstallerImage returns the installer image that config installs: the one
// of its UnattendedInstallConfig, or the one of .machine.install otherwise,
// as Talos accepts only one of them.
func InstallerImage(config []byte) (string, error) {
	provider, err := configloader.NewFromBytes(config)
	if err != nil {
		return "", fmt.Errorf("failed to load config: %w", err)
	}

	var image string

	if unattended := provider.UnattendedInstallConfig(); unattended != nil {
		image = unattended.InstallerImage()
	} else if machine := provider.Machine(); machine != nil && machine.Install() != nil {
		image = machine.Install().Image()
	}

	if image == "" {
		return "", errNoInstaller
	}

	return image, nil
}

// taggedWith reports whether the tag of image is version, with or without
// the prefix v, or version with a suffix, such as 1.14.8-sd.
func taggedWith(image, version string) bool {
	image, _, _ = strings.Cut(image, "@")

	colon := strings.LastIndex(image, ":")
	if colon < 0 || strings.Contains(image[colon:], "/") {
		return false
	}

	tag, version := strings.TrimPrefix(image[colon+1:], "v"), strings.TrimPrefix(version, "v")

	return tag == version || strings.HasPrefix(tag, version+"-")
}

// Behind reports whether running is an older version of Talos than target.
// Invalid versions are never behind.
func Behind(running, target string) bool {
	running, target = canonicalVersion(running), canonicalVersion(target)

	return semver.IsValid(running) && semver.IsValid(target) && semver.Compare(running, target) < 0
}

// SameVersion reports whether running is version of Talos, with or without
// the prefix v.
func SameVersion(running, version string) bool {
	running, version = canonicalVersion(running), canonicalVersion(version)
	if semver.IsValid(running) && semver.IsValid(version) {
		return semver.Compare(running, version) == 0
	}

	return running == version
}

func canonicalVersion(version string) string {
	return "v" + strings.TrimPrefix(version, "v")
}
