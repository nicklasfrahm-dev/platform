package talosrelease

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

// Planner plans the upgrades of the patches, see Service.
type Planner interface {
	PlanUpgrade(ctx context.Context, organization string) (Upgrade, error)
}

// Driver upgrades the patches of an organization to the latest stable Talos
// release and enables auto-merge on the pull request, so that it merges
// once CI built the patches. It implements TalosRelease tasks.
type Driver struct {
	patches Planner
}

var _ task.Driver = (*Driver)(nil)

// NewDriver creates a driver that plans upgrades with patches.
func NewDriver(patches Planner) *Driver {
	return &Driver{patches: patches}
}

// Spec returns the spec of the TalosRelease task of organization.
func Spec(organization string) task.TaskSpec {
	return task.TaskSpec{Type: task.TalosRelease, Application: organization}
}

// Plan implements task.Driver. The application is the organization under
// patches/.
func (d *Driver) Plan(ctx context.Context, spec task.TaskSpec) (task.Change, error) {
	upgrade, err := d.patches.PlanUpgrade(ctx, spec.Application)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrUpToDate) || errors.Is(err, ErrInvalidVersions) {
		return task.Change{}, fmt.Errorf("%w: %w", task.ErrInvalid, err)
	}

	if err != nil {
		return task.Change{}, fmt.Errorf("failed to plan upgrade of the %s patches: %w", spec.Application, err)
	}

	before, after := upgrade.From, upgrade.To

	var body strings.Builder

	fmt.Fprintf(&body, "Builds the `%s` patches against Talos %s instead of %s, with the pkgs version and "+
		"`talos/pkg/machinery` of that release.", upgrade.Organization, after.TalosVersion, before.TalosVersion)

	if upgrade.RootMachinery != "" {
		body.WriteString(" The root module requires that `talos/pkg/machinery` too, so that up knows which " +
			"upgrades the release supports.")
	}

	body.WriteString("\n\n| Pin | From | To |\n| --- | --- | --- |\n")
	fmt.Fprintf(&body, "| `talosVersion` | %s | %s |\n", before.TalosVersion, after.TalosVersion)
	fmt.Fprintf(&body, "| `pkgsVersion` | %s | %s |\n", before.PkgsVersion, after.PkgsVersion)

	for _, dir := range upgrade.Modules() {
		fmt.Fprintf(&body, "| `vendorHash` of `%s` | `%s` | `%s` |\n", dir, before.VendorHashes[dir], after.VendorHashes[dir])
	}

	if upgrade.RootMachinery != "" {
		fmt.Fprintf(&body, "| `talos/pkg/machinery` of the root module | %s | %s |\n",
			upgrade.RootMachinery, after.TalosVersion)
	}

	body.WriteString("\nAuto-merge is enabled, so this merges once CI built the patches, which then publishes " +
		"their installer images.\n")

	title := fmt.Sprintf("feat(tools): build the %s patches against talos %s", upgrade.Organization, after.TalosVersion)

	return task.Change{
		Title:       title,
		Description: body.String(),
		Base:        upgrade.Revision,
		Files:       upgrade.Files,
		AutoMerge:   true,
	}, nil
}
