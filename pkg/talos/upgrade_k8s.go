package talos

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/siderolabs/go-kubernetes/kubernetes/upgrade"
	"github.com/siderolabs/talos/pkg/machinery/api/common"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/siderolabs/talos/pkg/machinery/compatibility"
	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/stdpatches"
	"github.com/siderolabs/talos/pkg/machinery/resources/k8s"
	"golang.org/x/mod/semver"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

var (
	// ErrKubernetesUnsupported is returned if a cluster cannot be upgraded
	// to its version of Kubernetes, as talosctl upgrade-k8s refuses it: a
	// node would run a version of Talos that does not support it, or it is
	// neither a patch nor the next minor version of the oldest kubelet.
	ErrKubernetesUnsupported = errors.New("unsupported upgrade of Kubernetes")
	// ErrKubernetesRemoved is returned if a cluster uses flags, feature
	// gates, admission plugins or versions of resources that the version of
	// Kubernetes that it is upgraded to removes.
	ErrKubernetesRemoved = errors.New("cluster uses what the version of Kubernetes removes")

	errNoKubernetesImage = errors.New("config sets no image")
	errNoControlPlane    = errors.New("no control plane node responds")
	errNoPod             = errors.New("no pod")
	errNoNode            = errors.New("no Kubernetes node")
	errPodNotReady       = errors.New("pod is not ready")
	errImage             = errors.New("runs image")
)

// KubernetesComponent is a component of Kubernetes that is upgraded on its
// own.
type KubernetesComponent string

// The components of Kubernetes, named as the static pods and the service
// that Talos runs them as.
const (
	KubeAPIServer         KubernetesComponent = k8s.APIServerID
	KubeControllerManager KubernetesComponent = k8s.ControllerManagerID
	KubeScheduler         KubernetesComponent = k8s.SchedulerID
	Kubelet               KubernetesComponent = KubernetesComponent(k8s.KubeletID)
)

// KubernetesComponents returns the components of Kubernetes in the order
// that talosctl upgrade-k8s upgrades them: every static pod of the control
// plane on all nodes of the control plane before the next, the API server
// first, then the kubelets of all nodes, so that no component is ever newer
// than an API server.
func KubernetesComponents() []KubernetesComponent {
	return []KubernetesComponent{KubeAPIServer, KubeControllerManager, KubeScheduler, Kubelet}
}

// StaticPod reports whether the component is a static pod of the control
// plane, unlike the kubelet, which runs on every node.
func (c KubernetesComponent) StaticPod() bool {
	return c != Kubelet
}

// KubernetesImages are the images of the components of Kubernetes of a
// node. The images of the static pods are empty on workers.
type KubernetesImages struct {
	APIServer         string
	ControllerManager string
	Scheduler         string
	Kubelet           string
}

// Image returns the image of component.
func (i KubernetesImages) Image(component KubernetesComponent) string {
	switch component {
	case KubeAPIServer:
		return i.APIServer
	case KubeControllerManager:
		return i.ControllerManager
	case KubeScheduler:
		return i.Scheduler
	case Kubelet:
		return i.Kubelet
	}

	return ""
}

// ConfigImages returns the images of the components of Kubernetes that a
// node runs once config is applied to it. The images of the static pods are
// only set by configs of the control plane.
func ConfigImages(data []byte) (KubernetesImages, error) {
	provider, err := configloader.NewFromBytes(data)
	if err != nil {
		return KubernetesImages{}, fmt.Errorf("failed to load config: %w", err)
	}

	var images KubernetesImages

	if kubelet := provider.K8sKubeletConfig(); kubelet != nil {
		images.Kubelet = kubelet.Image()
	}

	if machine := provider.Machine(); machine == nil || !machine.Type().IsControlPlane() {
		return images, nil
	}

	if apiServer := provider.K8sAPIServerConfig(); apiServer != nil {
		images.APIServer = apiServer.Image()
	}

	if controllerManager := provider.K8sControllerManagerConfig(); controllerManager != nil {
		images.ControllerManager = controllerManager.Image()
	}

	if scheduler := provider.K8sSchedulerConfig(); scheduler != nil {
		images.Scheduler = scheduler.Image()
	}

	return images, nil
}

// pinImages returns data with the images of the components of Kubernetes
// that a node runs, running, except the one of except, if any, so that
// applying it restarts no other component. Components that the node does not
// run are left alone.
func pinImages(data []byte, running KubernetesImages, except KubernetesComponent) ([]byte, error) {
	provider, err := configloader.NewFromBytes(data)
	if err != nil {
		return nil, fmt.Errorf("failed to load config: %w", err)
	}

	var patches []configpatcher.Patch

	for _, component := range KubernetesComponents() {
		image := running.Image(component)
		if image == "" || component == except {
			continue
		}

		patch, err := stdpatches.PreparePatch(imagePatch(provider, component, image))
		if err != nil {
			return nil, fmt.Errorf("failed to pin image of %s: %w", component, err)
		}

		patches = append(patches, patch)
	}

	if len(patches) == 0 {
		return data, nil
	}

	patched, err := configpatcher.Apply(configpatcher.WithBytes(data), patches)
	if err != nil {
		return nil, fmt.Errorf("failed to pin images of Kubernetes: %w", err)
	}

	pinned, err := patched.Bytes()
	if err != nil {
		return nil, fmt.Errorf("failed to encode config: %w", err)
	}

	return pinned, nil
}

// imagePatch returns the patch that sets the image of component in cfg, in
// the documents that cfg configures it with, as talosctl upgrade-k8s does.
func imagePatch(cfg config.Container, component KubernetesComponent, image string) ([]byte, error) {
	var (
		patch []byte
		err   error
	)

	switch component {
	case KubeAPIServer:
		patch, err = stdpatches.WithKubeAPIServerImage(stdpatches.GuessVersionContractKubeAPIServer(cfg), image)
	case KubeControllerManager:
		patch, err = stdpatches.WithKubeControllerManagerImage(
			stdpatches.GuessVersionContractKubeControllerManager(cfg), image)
	case KubeScheduler:
		patch, err = stdpatches.WithKubeSchedulerImage(stdpatches.GuessVersionContractKubeScheduler(cfg), image)
	case Kubelet:
		patch, err = stdpatches.WithKubeletImage(stdpatches.GuessVersionContractKubelet(cfg), image)
	default:
		return nil, fmt.Errorf("%w for %s", errNoKubernetesImage, component)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to patch image of %s: %w", component, err)
	}

	return patch, nil
}

// KubernetesChecks is what is checked before the version of Kubernetes of a
// cluster is upgraded on Path: its nodes, through their Talos API with
// Talosconfig, and its resources, through its Kubernetes API with
// Kubernetes.
type KubernetesChecks struct {
	Path         *upgrade.Path
	Talosconfig  *clientconfig.Config
	Kubernetes   *rest.Config
	ControlPlane []string
	Workers      []string
}

// CheckRemoved checks, as talosctl upgrade-k8s does, that the components of
// Kubernetes of the nodes use no flag, feature gate or admission plugin and
// the cluster no version of a resource that is removed on the upgrade path.
// What is used is returned wrapped in ErrKubernetesRemoved.
func CheckRemoved(ctx context.Context, checks KubernetesChecks) error {
	talos, err := client.New(ctx, client.WithConfig(checks.Talosconfig), client.WithDefaultGRPCDialOptions(),
		client.WithEndpoints(checks.ControlPlane...))
	if err != nil {
		return fmt.Errorf("failed to connect to the control plane: %w", err)
	}

	defer func() { _ = talos.Close() }()

	upgradeChecks, err := upgrade.NewChecks(checks.Path, talos.State(), checks.Kubernetes,
		checks.ControlPlane, checks.Workers, func(string, ...any) {})
	if err != nil {
		return fmt.Errorf("failed to check upgrade of Kubernetes: %w", err)
	}

	err = upgradeChecks.Run(ctx)

	if _, ok := errors.AsType[upgrade.ComponentRemovedItemsError](err); ok {
		return fmt.Errorf("%w %s: %w", ErrKubernetesRemoved, checks.Path.ToVersion(), err)
	}

	if err != nil {
		return fmt.Errorf("failed to check upgrade of Kubernetes: %w", err)
	}

	return nil
}

// checkKubernetes checks, before any node is touched, that the cluster of
// plan can be upgraded to its version of Kubernetes, as talosctl
// upgrade-k8s does: every node runs a version of Talos that supports it once
// the plan upgraded the node, the version is a patch or the next minor
// version of the oldest kubelet, and the cluster uses nothing that it
// removes. Nodes that did not respond when planned are left out.
func (r *Rollouts) checkKubernetes(ctx context.Context, cls *Cluster, configs *Configs, plan RolloutPlan) error {
	checks, oldest, err := checkVersions(plan)
	if err != nil || oldest == "" || len(checks.ControlPlane) == 0 {
		return err
	}

	checks.Path, err = upgrade.NewPath(oldest, plan.KubernetesVersion)
	if err != nil || !checks.Path.IsSupported() {
		return fmt.Errorf("%w from %s to %s, upgrade one minor version at a time", ErrKubernetesUnsupported,
			oldest, plan.KubernetesVersion)
	}

	checks.Kubernetes, err = kubernetesConfig(ctx, r.applier(configs), cls)
	if err != nil {
		return err
	}

	checks.Talosconfig = configs.Talosconfig

	check := r.CheckRemoved
	if check == nil {
		check = CheckRemoved
	}

	return check(ctx, checks)
}

// checkVersions checks that every node of plan that responded when planned
// runs a version of Talos that supports the version of Kubernetes of plan
// once the plan upgraded it. It returns the nodes to check by their role
// and the oldest version of Kubernetes that a kubelet runs, if any.
func checkVersions(plan RolloutPlan) (KubernetesChecks, string, error) {
	target, err := compatibility.ParseKubernetesVersion(plan.KubernetesVersion)
	if err != nil {
		return KubernetesChecks{}, "", fmt.Errorf("%w %q: %w", ErrKubernetesUnsupported, plan.KubernetesVersion, err)
	}

	var (
		checks KubernetesChecks
		oldest string
	)

	for _, node := range plan.Nodes {
		if node.From == "" {
			continue
		}

		err := supports(target, node, plan.TalosVersion)
		if err != nil {
			return KubernetesChecks{}, "", err
		}

		if node.KubernetesFrom != "" &&
			(oldest == "" || semver.Compare(canonicalVersion(node.KubernetesFrom), canonicalVersion(oldest)) < 0) {
			oldest = node.KubernetesFrom
		}

		if node.ControlPlane {
			checks.ControlPlane = append(checks.ControlPlane, node.Host)
		} else {
			checks.Workers = append(checks.Workers, node.Host)
		}
	}

	return checks, oldest, nil
}

// supports returns nil if node runs a version of Talos that supports target
// once the plan upgraded it to the version talosVersion, as talosctl
// upgrade-k8s requires it of every node.
func supports(target *compatibility.KubernetesVersion, node NodeRollout, talosVersion string) error {
	running := plannedTalos(node, talosVersion)

	parsed, err := compatibility.ParseTalosVersion(&machineapi.VersionInfo{Tag: running})
	if err != nil {
		return fmt.Errorf("failed to parse version of Talos of %s: %w", node.Label(), err)
	}

	err = target.SupportedWith(parsed)
	if err != nil {
		return fmt.Errorf("%w on %s, which runs Talos %s: %w", ErrKubernetesUnsupported, node.Label(), running, err)
	}

	return nil
}

// plannedTalos returns the version of Talos that node runs once the plan
// upgraded it to talosVersion.
func plannedTalos(node NodeRollout, talosVersion string) string {
	if node.Upgrade() {
		return talosVersion
	}

	return node.From
}

// PullImages pulls the images of the components of Kubernetes of the served
// commit on the planned node, before any component is upgraded, as talosctl
// upgrade-k8s does, so that a component is only down while it restarts: the
// images of the static pods for the CRI and the one of the kubelet for
// Talos, which runs it. Nodes whose Talos API cannot pull images are left
// alone.
func (r *Rollouts) PullImages(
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

	images, err := ConfigImages(NodeConfig(member.configs.Pools[member.pool], member.cls.Hostname(member.node)))
	if err != nil {
		return err
	}

	applier := r.applier(member.configs)

	for _, component := range KubernetesComponents() {
		image := images.Image(component)
		if image == "" {
			continue
		}

		namespace := common.ContainerdNamespace_NS_CRI
		if component == Kubelet {
			namespace = common.ContainerdNamespace_NS_SYSTEM
		}

		err := applier.PullImage(ctx, node.Host, namespace, image)
		if status.Code(err) == codes.Unimplemented {
			return nil
		}

		if err != nil {
			return reachable(fmt.Errorf("failed to pull %s on %s: %w", image, node.Label(), err))
		}
	}

	return nil
}

// UpgradeKubernetes upgrades component of the planned node to the image of
// the served commit, as talosctl upgrade-k8s does: it applies the config of
// the node with the images of the other components that the node runs, so
// that only component restarts, and waits until the Kubernetes API reports
// that it runs the image and is ready: the mirror pod of a static pod, or
// the node with the version of the kubelet. The node is not drained, as the
// pods of the node keep running while a component restarts. It reports
// whether the config was applied, which it is not if the node already runs
// the image.
func (r *Rollouts) UpgradeKubernetes(
	ctx context.Context,
	src fs.FS,
	secretBundle []byte,
	plan RolloutPlan,
	node NodeRollout,
	component KubernetesComponent,
) (bool, error) {
	member, err := r.member(plan, src, secretBundle, node)
	if err != nil {
		return false, err
	}

	hostname := member.cls.Hostname(member.node)
	config := NodeConfig(member.configs.Pools[member.pool], hostname)

	images, err := ConfigImages(config)
	if err != nil {
		return false, err
	}

	image := images.Image(component)
	if image == "" {
		return false, fmt.Errorf("%w for %s of %s", errNoKubernetesImage, component, node.Label())
	}

	applier := r.applier(member.configs)

	running, err := applier.KubernetesImages(ctx, node.Host)
	if err != nil {
		return false, reachable(err)
	}

	applied := running.Image(component) != image
	if applied {
		config, err = pinImages(config, running, component)
		if err != nil {
			return false, err
		}

		_, err = applier.Apply(ctx, node.Host, config)
		if err != nil {
			return false, err
		}
	}

	target := kubernetesTarget{host: node.Host, name: hostname, component: component, image: image}

	return applied, r.waitKubernetes(ctx, applier, member.cls, node, target)
}

// waitKubernetes waits until the Kubernetes API of cls reports target as
// ready on the planned node.
func (r *Rollouts) waitKubernetes(
	ctx context.Context, applier *Applier, cls *Cluster, node NodeRollout, target kubernetesTarget,
) error {
	client, err := r.kubernetesClient(ctx, applier, cls)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, r.readyTimeout())
	defer cancel()

	var last error

	err = poll(ctx, applier.pollInterval(), func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, ApplyTimeout)
		defer cancel()

		last = target.ready(ctx, client)

		return last
	})
	if err != nil {
		return fmt.Errorf("%w: %s on %s: %w", ErrNotReady, target.component, node.Label(), cmp.Or(last, err))
	}

	return nil
}

// kubernetesTarget is a component of Kubernetes that must run image on the
// node at host, which is called name, unless it is empty.
type kubernetesTarget struct {
	host      string
	name      string
	component KubernetesComponent
	image     string
}

// ready returns nil if the Kubernetes API reports the component of the node
// as running its image and ready, as talosctl upgrade-k8s checks it, or why
// it is not.
func (t kubernetesTarget) ready(ctx context.Context, client kubernetes.Interface) error {
	if t.component.StaticPod() {
		return t.podReady(ctx, client)
	}

	return t.kubeletReady(ctx, client)
}

// podReady returns nil if the mirror pod of the static pod of the component
// on the node runs its image and is ready.
func (t kubernetesTarget) podReady(ctx context.Context, client kubernetes.Interface) error {
	pods, err := client.CoreV1().Pods(metav1.NamespaceSystem).List(ctx,
		metav1.ListOptions{LabelSelector: "k8s-app=" + string(t.component)})
	if err != nil {
		return fmt.Errorf("failed to list pods of %s: %w", t.component, err)
	}

	for _, pod := range pods.Items {
		if pod.Status.HostIP != t.host && (t.name == "" || pod.Spec.NodeName != t.name) {
			continue
		}

		if len(pod.Spec.Containers) == 0 || pod.Spec.Containers[0].Image != t.image {
			return fmt.Errorf("%w %s, want %s", errImage, containerImage(pod), t.image)
		}

		if !podReady(pod) {
			return errPodNotReady
		}

		return nil
	}

	return fmt.Errorf("%w of %s on %s", errNoPod, t.component, t.host)
}

// kubeletReady returns nil if the node runs the version of the image of the
// kubelet and is ready.
func (t kubernetesTarget) kubeletReady(ctx context.Context, client kubernetes.Interface) error {
	version, err := imageTag(t.image)
	if err != nil {
		return err
	}

	// The tags of the variants of the image of the kubelet, which are not
	// part of the version that it reports.
	version = strings.TrimSuffix(strings.TrimSuffix(version, "-fat"), "-slim")

	nodes, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("failed to list nodes: %w", err)
	}

	for _, node := range nodes.Items {
		if !t.is(node) {
			continue
		}

		if running := node.Status.NodeInfo.KubeletVersion; running != version {
			return fmt.Errorf("%w %s, want %s", errRuns, running, version)
		}

		if !nodeReady(&node) {
			return errNodeNotReady
		}

		return nil
	}

	return fmt.Errorf("%w %s", errNoNode, t.host)
}

// is reports whether node is the node of the target, by its address, as
// talosctl upgrade-k8s finds it, or by its name.
func (t kubernetesTarget) is(node corev1.Node) bool {
	if t.name != "" && node.Name == t.name {
		return true
	}

	for _, address := range node.Status.Addresses {
		if address.Address == t.host {
			return true
		}
	}

	return false
}

func containerImage(pod corev1.Pod) string {
	if len(pod.Spec.Containers) == 0 {
		return "nothing"
	}

	return pod.Spec.Containers[0].Image
}

func podReady(pod corev1.Pod) bool {
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady {
			return condition.Status == corev1.ConditionTrue
		}
	}

	return false
}

// kubernetesConfig returns the config of the Kubernetes API of cls with the
// admin kubeconfig of the first node of its control plane that responds, as
// talosctl gets it.
func kubernetesConfig(ctx context.Context, applier *Applier, cls *Cluster) (*rest.Config, error) {
	var errs []error

	for _, pool := range cls.Meta.Pools {
		if pool.Role != RoleControlPlane {
			continue
		}

		for _, node := range pool.Nodes {
			kubeconfig, err := applier.Kubeconfig(ctx, node.Host)
			if err != nil {
				errs = append(errs, err)

				continue
			}

			config, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
			if err != nil {
				return nil, fmt.Errorf("failed to load kubeconfig of %s: %w", nodeLabel(node), err)
			}

			return config, nil
		}
	}

	return nil, fmt.Errorf("%w with a kubeconfig: %w", errNoControlPlane, errors.Join(errs...))
}

// kubernetesClient connects to the Kubernetes API of cls.
//
//nolint:ireturn // The client is faked in tests.
func (r *Rollouts) kubernetesClient(ctx context.Context, applier *Applier, cls *Cluster) (kubernetes.Interface, error) {
	config, err := kubernetesConfig(ctx, applier, cls)
	if err != nil {
		return nil, err
	}

	connect := r.Kubernetes
	if connect == nil {
		connect = func(config *rest.Config) (kubernetes.Interface, error) { return kubernetes.NewForConfig(config) }
	}

	client, err := connect(config)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to the Kubernetes API of %s: %w", cls.Meta.Name, err)
	}

	return client, nil
}

// reachable wraps err in ErrUnreachable if it is from a node that could not
// be reached, so that the node is skipped.
func reachable(err error) error {
	if err != nil && unreachable(err) {
		return fmt.Errorf("%w: %w", ErrUnreachable, err)
	}

	return err
}
