// Package talostest simulates the Talos API of nodes for tests.
package talostest

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"

	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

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
	// KubernetesVersions are the versions of Kubernetes that the kubelets
	// of the hosts run, or KubernetesVersion if missing.
	KubernetesVersions map[string]string
	// Schematics are the schematics that the hosts run, or Schematic if
	// missing. An upgrade installs the schematic of its image, or none if
	// the image factory did not build it.
	Schematics map[string]string
	// Stuck are the hosts whose upgrades fail on the node, so that they keep
	// running their version.
	Stuck map[string]bool

	mu      sync.Mutex
	applied map[string][]byte
	order   []string
	calls   []string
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

func (n *Nodes) record(host, call string) {
	n.calls = append(n.calls, host+" "+call)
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

func (c *node) KubernetesVersion(context.Context) (string, error) {
	nodes := c.nodes

	nodes.mu.Lock()
	defer nodes.mu.Unlock()

	nodes.record(c.host, "kubernetes version")

	return cmp.Or(nodes.KubernetesVersions[c.host], KubernetesVersion), nil
}

func (*node) Close() error {
	return nil
}
