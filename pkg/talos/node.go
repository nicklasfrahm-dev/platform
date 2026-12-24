package talos

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cosi-project/runtime/pkg/safe"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	"github.com/siderolabs/talos/pkg/machinery/resources/k8s"
	"github.com/siderolabs/talos/pkg/machinery/resources/runtime"
)

var (
	errNoVersion = errors.New("node reported no version")
	errNoTag     = errors.New("image has no tag")
)

// Node is the Talos API of a node.
type Node interface {
	// ApplyConfiguration applies config in the default mode of talosctl,
	// which applies it without a reboot.
	ApplyConfiguration(ctx context.Context, config []byte) error
	// MachineStatus returns the status of the node.
	MachineStatus(ctx context.Context) (MachineStatus, error)
	// Reboot reboots the node.
	Reboot(ctx context.Context) error
	// Upgrade upgrades the node to the Talos of the installer image. The
	// node cordons and drains itself, installs image and reboots into it,
	// after the request returned.
	Upgrade(ctx context.Context, image string) error
	// Version returns the version of Talos that the node runs, such as
	// v1.14.8, or an error unless the Talos API of the node responds.
	Version(ctx context.Context) (string, error)
	// Schematic returns the schematic of the image factory that the image
	// of the node was built from, or empty if it was not built by one.
	Schematic(ctx context.Context) (string, error)
	// KubernetesVersion returns the version of Kubernetes that the kubelet
	// of the node runs, the tag of its image such as v1.34.2.
	KubernetesVersion(ctx context.Context) (string, error)
	// Close closes the connection to the node.
	Close() error
}

// MachineStatus is the status of a node, as Talos reports it.
type MachineStatus struct {
	// Stage is the stage of the node, such as booting or running.
	Stage string
	// Ready reports that the services of the node are healthy.
	Ready bool
	// UnmetConditions are why the node is not ready, such as
	// "etcd: service not healthy".
	UnmetConditions []string
}

// Dialer connects to the Talos API of the nodes of a cluster.
type Dialer interface {
	// Dial connects to the node at host with the credentials of the
	// cluster.
	Dial(ctx context.Context, host string) (Node, error)
	// DialMaintenance connects to the node at host in maintenance mode,
	// which is how new nodes are installed, without verifying it.
	DialMaintenance(ctx context.Context, host string) (Node, error)
}

// ClientDialer connects to nodes with the Talos client and the talosconfig
// of their cluster, as talosctl does.
type ClientDialer struct {
	Config *clientconfig.Config
}

var _ Dialer = ClientDialer{}

// Dial implements Dialer.
//
//nolint:ireturn // Nodes are faked in tests.
func (d ClientDialer) Dial(ctx context.Context, host string) (Node, error) {
	talos, err := client.New(ctx,
		client.WithConfig(d.Config), client.WithDefaultGRPCDialOptions(), client.WithEndpoints(host))
	if err != nil {
		return nil, fmt.Errorf("failed to connect to %s: %w", host, err)
	}

	return &clientNode{client: talos, host: host}, nil
}

// DialMaintenance implements Dialer.
//
//nolint:ireturn // Nodes are faked in tests.
func (ClientDialer) DialMaintenance(ctx context.Context, host string) (Node, error) {
	talos, err := client.New(ctx, client.WithDefaultGRPCDialOptions(), client.WithMaintenanceMode(host, nil))
	if err != nil {
		return nil, fmt.Errorf("failed to connect to %s in maintenance mode: %w", host, err)
	}

	return &clientNode{client: talos}, nil
}

// clientNode is a node reached with the Talos client. Requests are sent to
// host, unless it is empty, as in maintenance mode, which serves only the
// node itself.
type clientNode struct {
	client *client.Client
	host   string
}

func (n *clientNode) ApplyConfiguration(ctx context.Context, config []byte) error {
	_, err := n.client.ApplyConfiguration(n.target(ctx), &machineapi.ApplyConfigurationRequest{
		Data: config,
		Mode: machineapi.ApplyConfigurationRequest_AUTO,
	})
	if err != nil {
		return fmt.Errorf("failed to apply config: %w", err)
	}

	return nil
}

func (n *clientNode) MachineStatus(ctx context.Context) (MachineStatus, error) {
	status, err := safe.StateGet[*runtime.MachineStatus](n.target(ctx), n.client.State(),
		runtime.NewMachineStatus().Metadata())
	if err != nil {
		return MachineStatus{}, fmt.Errorf("failed to get machine status: %w", err)
	}

	spec := status.TypedSpec()
	unmet := make([]string, 0, len(spec.Status.UnmetConditions))

	for _, condition := range spec.Status.UnmetConditions {
		unmet = append(unmet, condition.Name+": "+condition.Reason)
	}

	return MachineStatus{Stage: spec.Stage.String(), Ready: spec.Status.Ready, UnmetConditions: unmet}, nil
}

func (n *clientNode) Reboot(ctx context.Context) error {
	err := n.client.Reboot(n.target(ctx))
	if err != nil {
		return fmt.Errorf("failed to reboot: %w", err)
	}

	return nil
}

// Upgrade uses the upgrade of the machine API, which is deprecated for the
// lifecycle API. Only the former runs the whole upgrade on the node: the
// latter leaves draining and rebooting the node to the client, which up
// cannot finish if it runs on the node that it upgrades.
func (n *clientNode) Upgrade(ctx context.Context, image string) error {
	//nolint:staticcheck // See above, the machine API is served until Talos 1.18.
	_, err := n.client.UpgradeWithOptions(n.target(ctx),
		client.WithUpgradeImage(image), client.WithUpgradeRebootMode(machineapi.UpgradeRequest_DEFAULT))
	if err != nil {
		return fmt.Errorf("failed to upgrade: %w", err)
	}

	return nil
}

func (n *clientNode) Version(ctx context.Context) (string, error) {
	resp, err := n.client.Version(n.target(ctx))
	if err != nil {
		return "", fmt.Errorf("failed to get version: %w", err)
	}

	for _, message := range resp.GetMessages() {
		if tag := message.GetVersion().GetTag(); tag != "" {
			return tag, nil
		}
	}

	return "", errNoVersion
}

// Schematic returns the version of the extension that the image factory adds
// to the images it builds, which is their schematic.
func (n *clientNode) Schematic(ctx context.Context) (string, error) {
	statuses, err := safe.StateListAll[*runtime.ExtensionStatus](n.target(ctx), n.client.State())
	if err != nil {
		return "", fmt.Errorf("failed to get extensions: %w", err)
	}

	for status := range statuses.All() {
		if metadata := status.TypedSpec().Metadata; metadata.Name == constants.ImageFactorySchematicExtensionName {
			return metadata.Version, nil
		}
	}

	return "", nil
}

// KubernetesVersion returns the tag of the image of the kubelet that the node
// runs.
func (n *clientNode) KubernetesVersion(ctx context.Context) (string, error) {
	kubelet, err := safe.StateGet[*k8s.KubeletSpec](n.target(ctx), n.client.State(),
		k8s.NewKubeletSpec(k8s.NamespaceName, k8s.KubeletID).Metadata())
	if err != nil {
		return "", fmt.Errorf("failed to get kubelet: %w", err)
	}

	return imageTag(kubelet.TypedSpec().Image)
}

// imageTag returns the tag of image, such as v1.34.2 of
// ghcr.io/siderolabs/kubelet:v1.34.2, without its digest.
func imageTag(image string) (string, error) {
	image, _, _ = strings.Cut(image, "@")

	tag := image[strings.LastIndex(image, "/")+1:]

	_, tag, ok := strings.Cut(tag, ":")
	if !ok || tag == "" {
		return "", fmt.Errorf("%w: %q", errNoTag, image)
	}

	return tag, nil
}

func (n *clientNode) Close() error {
	err := n.client.Close()
	if err != nil {
		return fmt.Errorf("failed to close connection: %w", err)
	}

	return nil
}

// target sends requests of ctx to host, unless it is empty.
func (n *clientNode) target(ctx context.Context) context.Context {
	if n.host == "" {
		return ctx
	}

	return client.WithNode(ctx, n.host)
}
