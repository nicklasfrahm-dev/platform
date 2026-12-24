// Package talostest simulates the Talos API of nodes for tests.
package talostest

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"

	"github.com/siderolabs/talos/pkg/machinery/api/common"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8slabels "k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/nicklasfrahm-dev/platform/pkg/talos"
)

var (
	// ErrRejected is returned by nodes that reject a config.
	ErrRejected = errors.New("config rejected")
	// ErrDown is returned while the Talos API of a node is down.
	ErrDown = errors.New("node is down")
)

const (
	// UnmetCondition is why a node that is not ready is not ready.
	UnmetCondition = "etcd: service not healthy"
	// Version is the version of Talos that nodes run, unless Versions sets
	// another.
	Version = "v1.14.7"
	// Schematic is the schematic that nodes run, unless Schematics sets
	// another: the one of the image factory without extensions, which the
	// generated configs install.
	Schematic = "376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba"
	// KubernetesVersion is the version of Kubernetes that the kubelets of
	// nodes run, unless KubernetesVersions sets another.
	KubernetesVersion = "v1.37.3"
)

// Nodes simulates the Talos API of nodes by their host. Its fields script
// the nodes and must be set before it is used.
type Nodes struct {
	// Reject are the hosts that reject every config, also in maintenance
	// mode.
	Reject map[string]bool
	// Maintenance are the hosts in maintenance mode, which only accept
	// configs in maintenance mode.
	Maintenance map[string]bool
	// Unready are the hosts that are never ready.
	Unready map[string]bool
	// Unreachable are the hosts whose Talos API cannot be reached, also in
	// maintenance mode, so that configs cannot be applied to them.
	Unreachable map[string]bool
	// Down is how many calls of Version fail before the nodes respond.
	Down int
	// Versions are the versions of Talos that the hosts run, or Version if
	// missing. An upgrade installs the version of the tag of its image,
	// without a suffix such as -sd.
	Versions map[string]string
	// KubernetesVersions are the versions of Kubernetes that the components
	// of the hosts run, or KubernetesVersion if missing, until a config is
	// applied to them, whose images they run then.
	KubernetesVersions map[string]string
	// Schematics are the schematics that the hosts run, or Schematic if
	// missing. An upgrade installs the schematic of its image, or none if
	// the image factory did not build it.
	Schematics map[string]string
	// Stuck are the hosts whose upgrades fail on the node, so that they keep
	// running their version.
	Stuck map[string]bool
	// Workers are the hosts that run no static pods of the control plane,
	// unless a config of the control plane was applied to them.
	Workers map[string]bool
	// Removed is returned by CheckRemoved, as if the cluster used what the
	// version of Kubernetes that it is upgraded to removes.
	Removed error

	mu      sync.Mutex
	applied map[string][]byte
	order   []string
	calls   []string
	hosts   []string
}

var _ talos.Dialer = (*Nodes)(nil)

// Dialer returns the nodes for any talosconfig, for talos.Rollout.
//
//nolint:ireturn // Implements the Dial field of talos.Rollout.
func (n *Nodes) Dialer(*clientconfig.Config) talos.Dialer {
	return n
}

// Dial implements talos.Dialer.
//
//nolint:ireturn // Implements talos.Dialer.
func (n *Nodes) Dial(_ context.Context, host string) (talos.Node, error) {
	return &node{nodes: n, host: host}, nil
}

// DialMaintenance implements talos.Dialer.
//
//nolint:ireturn // Implements talos.Dialer.
func (n *Nodes) DialMaintenance(_ context.Context, host string) (talos.Node, error) {
	return &node{nodes: n, host: host, maintenance: true}, nil
}

// Applied returns the last config applied to the node at host.
func (n *Nodes) Applied(host string) ([]byte, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()

	config, ok := n.applied[host]

	return config, ok
}

// AppliedHosts returns the hosts that configs were applied to, in order.
func (n *Nodes) AppliedHosts() []string {
	n.mu.Lock()
	defer n.mu.Unlock()

	return slices.Clone(n.order)
}

// Calls returns the calls to the nodes, such as "10.0.0.1 apply", in order.
func (n *Nodes) Calls() []string {
	n.mu.Lock()
	defer n.mu.Unlock()

	return slices.Clone(n.calls)
}

// Kubeconfig is the kubeconfig that the nodes serve.
const Kubeconfig = `apiVersion: v1
kind: Config
clusters:
  - name: test
    cluster:
      server: https://127.0.0.1:6443
contexts:
  - name: admin@test
    context:
      cluster: test
      user: admin
current-context: admin@test
users:
  - name: admin
    user:
      token: test
`

// Kubernetes returns the Kubernetes API of the nodes for any config, for
// talos.Rollouts. Every node that was called is a Kubernetes node, called
// by its host, with the mirror pods of the static pods that it runs. They
// run the images that the nodes run and are ready unless their node is
// Unready.
//
//nolint:ireturn // Implements the Kubernetes field of talos.Rollouts.
func (n *Nodes) Kubernetes(*rest.Config) (kubernetes.Interface, error) {
	client := fake.NewClientset()

	client.PrependReactor("list", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		n.mu.Lock()
		defer n.mu.Unlock()

		selector := action.(k8stesting.ListAction).GetListRestrictions().Labels //nolint:forcetypeassert // A list.
		list := &corev1.PodList{}

		for _, host := range n.hosts {
			images := n.images(host)

			for _, component := range talos.KubernetesComponents() {
				labels := map[string]string{"k8s-app": string(component)}
				if !component.StaticPod() || images.Image(component) == "" || !selector.Matches(k8slabels.Set(labels)) {
					continue
				}

				list.Items = append(list.Items, corev1.Pod{
					Name: string(component) + "-" + host, Namespace: metav1.NamespaceSystem, Labels: labels,
					Spec: corev1.PodSpec{
						NodeName:   host,
						Containers: []corev1.Container{{Name: string(component), Image: images.Image(component)}},
					},
					Status: corev1.PodStatus{
						HostIP:     host,
						Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: n.condition(host)}},
					},
				})
			}
		}

		return true, list, nil
	})

	client.PrependReactor("list", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		n.mu.Lock()
		defer n.mu.Unlock()

		list := &corev1.NodeList{}

		for _, host := range n.hosts {
			kubelet := n.images(host).Kubelet
			version := kubelet[strings.LastIndex(kubelet, ":")+1:]

			list.Items = append(list.Items, corev1.Node{
				Name: host,
				Status: corev1.NodeStatus{
					Addresses:  []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: host}},
					NodeInfo:   corev1.NodeSystemInfo{KubeletVersion: version},
					Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: n.condition(host)}},
				},
			})
		}

		return true, list, nil
	})

	return client, nil
}

// CheckRemoved implements the CheckRemoved field of talos.Rollouts. It
// records the check as "kubernetes check <path>" and returns Removed.
func (n *Nodes) CheckRemoved(_ context.Context, checks talos.KubernetesChecks) error {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.calls = append(n.calls, "kubernetes check "+checks.Path.String())

	return n.Removed
}

// SyncManifests implements the Manifests field of talos.Rollouts. It records
// the sync as "kubernetes sync manifests", with "with server-side apply" if
// it uses it.
func (n *Nodes) SyncManifests(_ context.Context, sync talos.ManifestSync) error {
	n.mu.Lock()
	defer n.mu.Unlock()

	call := "kubernetes sync manifests"
	if sync.SSA {
		call += " with server-side apply"
	}

	n.calls = append(n.calls, call)

	return nil
}

func (n *Nodes) record(host, call string) {
	n.calls = append(n.calls, host+" "+call)

	if !slices.Contains(n.hosts, host) {
		n.hosts = append(n.hosts, host)
	}
}

// images returns the images of Kubernetes that the node at host runs: the
// ones of the config applied last, or else the ones of its version of
// Kubernetes. It must be called with the lock held.
func (n *Nodes) images(host string) talos.KubernetesImages {
	if config, ok := n.applied[host]; ok {
		images, err := talos.ConfigImages(config)
		if err == nil {
			return images
		}
	}

	version := cmp.Or(n.KubernetesVersions[host], KubernetesVersion)
	images := talos.KubernetesImages{Kubelet: constants.KubeletImage + ":" + version}

	if !n.Workers[host] {
		images.APIServer = constants.KubernetesAPIServerImage + ":" + version
		images.ControllerManager = constants.KubernetesControllerManagerImage + ":" + version
		images.Scheduler = constants.KubernetesSchedulerImage + ":" + version
	}

	return images
}

// condition returns whether the node at host is ready, as a condition. It
// must be called with the lock held.
func (n *Nodes) condition(host string) corev1.ConditionStatus {
	if n.Unready[host] {
		return corev1.ConditionFalse
	}

	return corev1.ConditionTrue
}

// node is a connection to a simulated node.
type node struct {
	nodes       *Nodes
	host        string
	maintenance bool
}

func (c *node) ApplyConfiguration(_ context.Context, config []byte) error {
	nodes := c.nodes

	nodes.mu.Lock()
	defer nodes.mu.Unlock()

	call := "apply"
	if c.maintenance {
		call = "apply in maintenance mode"
	}

	nodes.record(c.host, call)

	if nodes.Unreachable[c.host] {
		//nolint:wrapcheck // The error of the Talos API of a node without a route to it.
		return status.Error(codes.Unavailable, "connection error: no route to host")
	}

	if nodes.Reject[c.host] || nodes.Maintenance[c.host] != c.maintenance {
		return ErrRejected
	}

	if nodes.applied == nil {
		nodes.applied = map[string][]byte{}
	}

	nodes.applied[c.host] = config
	nodes.order = append(nodes.order, c.host)

	return nil
}

func (c *node) MachineStatus(context.Context) (talos.MachineStatus, error) {
	nodes := c.nodes

	nodes.mu.Lock()
	defer nodes.mu.Unlock()

	nodes.record(c.host, "status")

	if nodes.Unready[c.host] {
		return talos.MachineStatus{Stage: "booting", UnmetConditions: []string{UnmetCondition}}, nil
	}

	return talos.MachineStatus{Stage: "running", Ready: true}, nil
}

func (c *node) Reboot(context.Context) error {
	c.nodes.mu.Lock()
	defer c.nodes.mu.Unlock()

	c.nodes.record(c.host, "reboot")

	return nil
}

func (c *node) Upgrade(_ context.Context, image string) error {
	nodes := c.nodes

	nodes.mu.Lock()
	defer nodes.mu.Unlock()

	nodes.record(c.host, "upgrade "+image)

	if nodes.Reject[c.host] {
		return ErrRejected
	}

	if nodes.Stuck[c.host] {
		return nil
	}

	if nodes.Versions == nil {
		nodes.Versions = map[string]string{}
	}

	if nodes.Schematics == nil {
		nodes.Schematics = map[string]string{}
	}

	version, _, _ := strings.Cut(image[strings.LastIndex(image, ":")+1:], "-")
	nodes.Versions[c.host] = "v" + strings.TrimPrefix(version, "v")
	nodes.Schematics[c.host] = talos.InstallerSchematic(image)

	return nil
}

func (c *node) Version(context.Context) (string, error) {
	nodes := c.nodes

	nodes.mu.Lock()
	defer nodes.mu.Unlock()

	nodes.record(c.host, "version")

	if nodes.Unreachable[c.host] {
		//nolint:wrapcheck // The error of the Talos API of a node without a route to it.
		return "", status.Error(codes.Unavailable, "connection error: no route to host")
	}

	if nodes.Down > 0 {
		nodes.Down--

		return "", ErrDown
	}

	return cmp.Or(nodes.Versions[c.host], Version), nil
}

func (c *node) Schematic(context.Context) (string, error) {
	nodes := c.nodes

	nodes.mu.Lock()
	defer nodes.mu.Unlock()

	nodes.record(c.host, "schematic")

	schematic, ok := nodes.Schematics[c.host]
	if !ok {
		return Schematic, nil
	}

	return schematic, nil
}

func (c *node) KubernetesImages(context.Context) (talos.KubernetesImages, error) {
	nodes := c.nodes

	nodes.mu.Lock()
	defer nodes.mu.Unlock()

	nodes.record(c.host, "kubernetes images")

	if nodes.Unreachable[c.host] {
		//nolint:wrapcheck // The error of the Talos API of a node without a route to it.
		return talos.KubernetesImages{}, status.Error(codes.Unavailable, "connection error: no route to host")
	}

	return nodes.images(c.host), nil
}

func (c *node) PullImage(_ context.Context, _ common.ContainerdNamespace, image string) error {
	nodes := c.nodes

	nodes.mu.Lock()
	defer nodes.mu.Unlock()

	nodes.record(c.host, "pull "+image)

	if nodes.Unreachable[c.host] {
		//nolint:wrapcheck // The error of the Talos API of a node without a route to it.
		return status.Error(codes.Unavailable, "connection error: no route to host")
	}

	return nil
}

func (c *node) Kubeconfig(context.Context) ([]byte, error) {
	nodes := c.nodes

	nodes.mu.Lock()
	defer nodes.mu.Unlock()

	nodes.record(c.host, "kubeconfig")

	if nodes.Unreachable[c.host] {
		//nolint:wrapcheck // The error of the Talos API of a node without a route to it.
		return nil, status.Error(codes.Unavailable, "connection error: no route to host")
	}

	return []byte(Kubeconfig), nil
}

func (*node) Close() error {
	return nil
}
