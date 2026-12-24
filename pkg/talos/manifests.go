package talos

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/siderolabs/go-kubernetes/kubernetes/manifests"
	"github.com/siderolabs/go-kubernetes/kubernetes/ssa"
	ssacli "github.com/siderolabs/go-kubernetes/kubernetes/ssa/cli"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/siderolabs/talos/pkg/machinery/compatibility"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

const (
	// ManifestReconcileTimeout bounds how long the objects of the bootstrap
	// manifests may take to be applied and reconciled, the default of
	// talosctl upgrade-k8s.
	ManifestReconcileTimeout = 5 * time.Minute

	manifestWaitInterval = 2 * time.Second
)

// ManifestSync is the sync of the bootstrap manifests of a cluster, such as
// CoreDNS and its inline manifests: the manifests that the nodes of its
// control plane render are read through their Talos API with Talosconfig and
// applied through its Kubernetes API with Kubernetes. SSA reports that every
// node runs Talos 1.13 or newer, which tracks the applied objects in an
// inventory, so that they are applied with server-side apply.
type ManifestSync struct {
	Talosconfig  *clientconfig.Config
	Kubernetes   *rest.Config
	ControlPlane []string
	SSA          bool
}

// SyncManifests syncs the bootstrap manifests of a cluster as talosctl
// upgrade-k8s does with its default flags, as Talos only creates the objects
// of its manifests that are missing. With server-side apply, it adopts the
// objects that belong to no other inventory, prunes the objects of the
// inventory that the manifests no longer contain, does not recreate objects
// whose immutable fields changed and waits until the objects that it
// changed are reconciled.
func SyncManifests(ctx context.Context, sync ManifestSync) error {
	talos, err := client.New(ctx, client.WithConfig(sync.Talosconfig), client.WithDefaultGRPCDialOptions(),
		client.WithEndpoints(sync.ControlPlane...))
	if err != nil {
		return fmt.Errorf("failed to connect to the control plane: %w", err)
	}

	defer func() { _ = talos.Close() }()

	objects, err := bootstrapManifests(ctx, talos, sync.ControlPlane)
	if err != nil {
		return err
	}

	if !sync.SSA {
		err = manifests.SyncWithLog(ctx, objects, sync.Kubernetes, false, func(string, ...any) {})
		if err != nil {
			return fmt.Errorf("failed to sync bootstrap manifests: %w", err)
		}

		return nil
	}

	return applyManifests(ctx, sync.Kubernetes, objects)
}

// bootstrapManifests returns the bootstrap manifests that the first node of
// controlPlane that responds renders, as talosctl reads them from one node.
func bootstrapManifests(
	ctx context.Context, talos *client.Client, controlPlane []string,
) ([]manifests.Manifest, error) {
	errs := make([]error, 0, len(controlPlane))

	for _, host := range controlPlane {
		objects, err := manifests.GetBootstrapManifests(client.WithNode(ctx, host), talos.State(), nil)
		if err == nil {
			return objects, nil
		}

		errs = append(errs, fmt.Errorf("%s: %w", host, err))
	}

	return nil, fmt.Errorf("%w with bootstrap manifests: %w", errNoControlPlane, errors.Join(errs...))
}

// applyManifests applies objects with server-side apply to the inventory of
// the bootstrap manifests of Talos and waits until they are reconciled.
func applyManifests(ctx context.Context, config *rest.Config, objects []manifests.Manifest) error {
	manager, err := ssa.NewManager(ctx, config, constants.KubernetesFieldManagerName,
		constants.KubernetesInventoryNamespace, constants.KubernetesBootstrapManifestsInventoryName)
	if err != nil {
		return fmt.Errorf("failed to sync bootstrap manifests: %w", err)
	}

	defer manager.Close()

	changes, err := manager.Apply(ctx, objects, ssa.ApplyOptions{
		InventoryPolicy: ssa.InventoryPolicyAdoptIfNoInventory,
		WaitTimeout:     ManifestReconcileTimeout,
		// ConfigMaps and Secrets are applied before the objects that refer
		// to them by a checksum, so that those are reconciled with them.
		CustomStageKinds: map[schema.GroupKind]struct{}{{Kind: "ConfigMap"}: {}, {Kind: "Secret"}: {}},
	})
	if err != nil {
		return fmt.Errorf("failed to apply bootstrap manifests: %w", err)
	}

	err = ssacli.Wait(ctx, changes, func(string, ...any) {}, manager,
		ssa.WaitOptions{Interval: manifestWaitInterval, Timeout: ManifestReconcileTimeout, FailFast: true})
	if err != nil {
		return fmt.Errorf("failed to wait for bootstrap manifests: %w", err)
	}

	return nil
}

// SyncManifests syncs the bootstrap manifests of the cluster of plan in src,
// see SyncManifests of the package, which talosctl upgrade-k8s does last,
// once Kubernetes was upgraded. They are applied with server-side apply
// unless a node runs a version of Talos older than 1.13 once the plan
// upgraded it.
func (r *Rollouts) SyncManifests(ctx context.Context, src fs.FS, secretBundle []byte, plan RolloutPlan) error {
	cls, configs, err := generateRollout(plan.Cluster, src, secretBundle)
	if err != nil {
		return err
	}

	sync := ManifestSync{Talosconfig: configs.Talosconfig, ControlPlane: controlPlaneHosts(cls)}

	sync.SSA, err = supportsSSA(plan)
	if err != nil {
		return err
	}

	sync.Kubernetes, err = kubernetesConfig(ctx, r.applier(configs), cls)
	if err != nil {
		return err
	}

	syncManifests := r.Manifests
	if syncManifests == nil {
		syncManifests = SyncManifests
	}

	return syncManifests(ctx, sync)
}

// supportsSSA reports whether every node of plan that responded when planned
// runs Talos 1.13 or newer once the plan upgraded it.
func supportsSSA(plan RolloutPlan) (bool, error) {
	for _, node := range plan.Nodes {
		if node.From == "" {
			continue
		}

		running := plannedTalos(node, plan.TalosVersion)

		parsed, err := compatibility.ParseTalosVersion(&machineapi.VersionInfo{Tag: running})
		if err != nil {
			return false, fmt.Errorf("failed to parse version of Talos of %s: %w", node.Label(), err)
		}

		if !parsed.SupportsSSAManifestSync() {
			return false, nil
		}
	}

	return true, nil
}

// controlPlaneHosts returns the hosts of the nodes of the control plane of
// cls.
func controlPlaneHosts(cls *Cluster) []string {
	var hosts []string

	for _, pool := range cls.Meta.Pools {
		if pool.Role != RoleControlPlane {
			continue
		}

		for _, node := range pool.Nodes {
			hosts = append(hosts, node.Host)
		}
	}

	return hosts
}
