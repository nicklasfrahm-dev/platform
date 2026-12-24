package task

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
)

// imageFactory builds the installer images of Talos for every release, so
// its images need not be checked for the new tag.
const imageFactory = "factory.talos.dev"

// ClusterPlanner plans the upgrades of the versions that clusters pin.
type ClusterPlanner interface {
	PlanKubernetesUpgrade(ctx context.Context, name string) (cluster.Upgrade, error)
	PlanTalosUpgrade(ctx context.Context, name string) (cluster.Upgrade, error)
}

// ImageTags lists the tags of an image in an OCI registry, such as
// helmrepo.OCIDriver, whose repository holds the image named name.
type ImageTags interface {
	Versions(ctx context.Context, repository *url.URL, name string) ([]string, error)
}

// KubernetesUpgradeDriver upgrades the Kubernetes version that the meta.yaml
// of a cluster pins by one minor version, to the latest release that its
// Talos version supports. It implements KubernetesUpgrade tasks.
type KubernetesUpgradeDriver struct {
	clusters ClusterPlanner
}

// NewKubernetesUpgradeDriver creates a driver that plans upgrades with
// clusters.
func NewKubernetesUpgradeDriver(clusters ClusterPlanner) *KubernetesUpgradeDriver {
	return &KubernetesUpgradeDriver{clusters: clusters}
}

// Plan implements Driver. The application is the directory of the cluster in
// clusters/.
func (d *KubernetesUpgradeDriver) Plan(ctx context.Context, spec TaskSpec) (Change, error) {
	upgrade, err := d.clusters.PlanKubernetesUpgrade(ctx, spec.Application)
	if err != nil {
		return Change{}, clusterPlanError(spec, err)
	}

	description := fmt.Sprintf("Upgrades Kubernetes of `%s` from %s to %s, the latest release of the next "+
		"minor version, or of the current one, that its Talos version supports, as Kubernetes is upgraded one "+
		"minor version at a time.\n\nOnce merged, the rollout of the cluster upgrades it as `talosctl upgrade-k8s` "+
		"does: the API servers, controller managers and schedulers of the control plane, each on every node "+
		"before the next, then the kubelets, the control plane first, and syncs the bootstrap manifests of Talos.\n",
		upgrade.Cluster, upgrade.From, upgrade.To)

	return Change{
		Title:       "feat(config): upgrade Kubernetes of " + upgrade.Cluster + " to " + upgrade.To,
		Description: description,
		Base:        upgrade.Revision,
		Files:       upgrade.Files,
	}, nil
}

// TalosUpgradeDriver upgrades the Talos version that the meta.yaml of a
// cluster pins to the latest patch of its minor version, or else of the next
// one, and tags the installer images of its config patches with it. It
// implements TalosUpgrade tasks.
type TalosUpgradeDriver struct {
	clusters ClusterPlanner
	images   ImageTags
}

// NewTalosUpgradeDriver creates a driver that plans upgrades with clusters
// and checks with images that the installer images are published.
func NewTalosUpgradeDriver(clusters ClusterPlanner, images ImageTags) *TalosUpgradeDriver {
	return &TalosUpgradeDriver{clusters: clusters, images: images}
}

// Plan implements Driver. The application is the directory of the cluster in
// clusters/. Installer images that are not built by the image factory, such
// as self-built ones, must already be published with the new tag.
func (d *TalosUpgradeDriver) Plan(ctx context.Context, spec TaskSpec) (Change, error) {
	upgrade, err := d.clusters.PlanTalosUpgrade(ctx, spec.Application)
	if err != nil {
		return Change{}, clusterPlanError(spec, err)
	}

	err = d.checkImages(ctx, upgrade.Images)
	if err != nil {
		return Change{}, err
	}

	var body strings.Builder

	fmt.Fprintf(&body, "Upgrades Talos of `%s` from %s to %s.\n\n", upgrade.Cluster, upgrade.From, upgrade.To)

	if len(upgrade.Images) > 0 {
		body.WriteString("| Installer image | Patch | From | To |\n| --- | --- | --- | --- |\n")

		for _, image := range upgrade.Images {
			fmt.Fprintf(&body, "| `%s` | `%s` | %s | %s |\n", image.Repository, image.File, image.From, image.To)
		}

		body.WriteString("\n")
	}

	body.WriteString("Once merged, the rollout of the cluster upgrades one node after another, the control plane first.\n")

	return Change{
		Title:       "feat(config): upgrade Talos of " + upgrade.Cluster + " to " + upgrade.To,
		Description: body.String(),
		Base:        upgrade.Revision,
		Files:       upgrade.Files,
	}, nil
}

// checkImages checks that the installer images that the image factory does
// not build are published with their new tag, as the rollout cannot upgrade
// the nodes otherwise.
func (d *TalosUpgradeDriver) checkImages(ctx context.Context, images []cluster.ImageUpgrade) error {
	for _, image := range images {
		host, name, _ := strings.Cut(image.Repository, "/")
		if host == imageFactory {
			continue
		}

		repository := &url.URL{Scheme: "oci", Host: host, Path: path.Dir("/" + name)}

		tags, err := d.images.Versions(ctx, repository, path.Base(name))
		if err != nil {
			return fmt.Errorf("failed to list the tags of %s: %w", image.Repository, err)
		}

		if !slices.Contains(tags, image.To) {
			return fmt.Errorf("%w: %s:%s is not published yet, build it before upgrading Talos",
				ErrInvalid, image.Repository, image.To)
		}
	}

	return nil
}

// RollsOutKubernetes reports whether a TalosRollout task rolls out an upgrade
// of Kubernetes rather than of Talos or of the config of the nodes: it
// planned to upgrade Kubernetes, but not Talos. Rollouts in doubt, such as
// those that did not plan yet, roll out Talos.
func RollsOutKubernetes(task Task) bool {
	return task.Spec.Type == TalosRollout &&
		slices.Contains(task.Status.Upgrades, TaskUpgradeKubernetes) &&
		!slices.Contains(task.Status.Upgrades, TaskUpgradeTalos)
}

// clusterPlanError marks the errors of clusters that cannot be upgraded as
// invalid tasks, which fail with the reason.
func clusterPlanError(spec TaskSpec, err error) error {
	if errors.Is(err, cluster.ErrNotFound) || errors.Is(err, cluster.ErrUpToDate) ||
		errors.Is(err, cluster.ErrInvalidMeta) {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return fmt.Errorf("failed to plan %s of %s: %w", spec.Type, spec.Application, err)
}
