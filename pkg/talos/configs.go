package talos

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/bundle"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	"github.com/siderolabs/talos/pkg/machinery/gendata"
	"github.com/siderolabs/talos/pkg/machinery/version"
	"go.yaml.in/yaml/v4"
)

// The defaults of talosctl gen config, which the configs were generated with
// before up generated them itself.
const (
	defaultInstallDisk = "/dev/sda"
	defaultDNSDomain   = "cluster.local"
	// installerSchematic is the schematic of the image factory without
	// extensions, whose installer is installed unless a patch sets another.
	installerSchematic = "376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba"
	// configComments render the configs with the documentation and examples
	// of their fields.
	configComments = encoder.CommentsDocs | encoder.CommentsExamples
)

var errInvalidEndpoint = errors.New("endpoint must be an https URL")

// Configs are the generated configs of a cluster.
type Configs struct {
	// Pools are the machine configs of the pools by name.
	Pools map[string][]byte
	// Talosconfig is the client configuration of the cluster.
	Talosconfig *clientconfig.Config
}

// DefaultInstallImage returns the installer that is installed unless a patch
// sets another: the metal installer of the image factory without extensions,
// in the version of the Talos library, as talosctl gen config does.
func DefaultInstallImage() string {
	return gendata.ImageFactory + "/metal-installer/" + installerSchematic + ":" + version.Tag
}

// Generate generates the configs of cls with secretBundle in memory, as
// talosctl gen config generates the configs of the roles and talosctl
// machineconfig patch the configs of the pools from them.
func Generate(cls *Cluster, secretBundle *secrets.Bundle) (*Configs, error) {
	base, err := generateRoles(cls, secretBundle)
	if err != nil {
		return nil, err
	}

	configs := &Configs{Pools: make(map[string][]byte, len(cls.Meta.Pools)), Talosconfig: base.TalosConfig()}

	roles := map[string][]byte{}

	for _, role := range []struct {
		name string
		kind machine.Type
	}{{RoleControlPlane, machine.TypeControlPlane}, {RoleWorker, machine.TypeWorker}} {
		roles[role.name], err = base.Serialize(configComments, role.kind)
		if err != nil {
			return nil, fmt.Errorf("failed to encode %s config: %w", role.name, err)
		}
	}

	for _, pool := range cls.Meta.Pools {
		configs.Pools[pool.Name], err = generatePool(cls, roles[pool.Role], pool.Name)
		if err != nil {
			return nil, err
		}
	}

	return configs, nil
}

// generateRoles generates the configs of the roles with the patches that
// apply to all nodes and to the roles.
func generateRoles(cls *Cluster, secretBundle *secrets.Bundle) (*bundle.Bundle, error) {
	endpoint, err := url.Parse(cls.Meta.Endpoint)
	if err != nil || endpoint.Scheme != "https" || endpoint.Host == "" {
		return nil, fmt.Errorf("%w: %q", errInvalidEndpoint, cls.Meta.Endpoint)
	}

	contract, err := versionContract(cls.Meta.TalosVersion)
	if err != nil {
		return nil, err
	}

	err = secretBundle.Validate(contract)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSecretBundle, err)
	}

	// The bundle would log to stderr, which the spinners of the client and
	// the logs of the server do not expect.
	options := []bundle.Option{bundle.WithVerbose(false), bundle.WithInputOptions(&bundle.InputOptions{
		ClusterName: cls.Meta.Name,
		Endpoint:    cls.Meta.Endpoint,
		KubeVersion: strings.TrimPrefix(cmp.Or(cls.Meta.KubernetesVersion, constants.DefaultKubernetesVersion), "v"),
		GenOptions: []generate.Option{
			generate.WithVersionContract(contract),
			generate.WithSecretsBundle(secretBundle),
			generate.WithInstallDisk(defaultInstallDisk),
			generate.WithInstallImage(DefaultInstallImage()),
			generate.WithAdditionalSubjectAltNames([]string{}),
			generate.WithDNSDomain(defaultDNSDomain),
			generate.WithClusterDiscovery(true),
		},
	})}

	patches, err := rolePatches(cls)
	if err != nil {
		return nil, err
	}

	generated, err := bundle.NewBundle(append(options, patches...)...)
	if err != nil {
		return nil, fmt.Errorf("failed to generate configs: %w", err)
	}

	return generated, nil
}

// versionContract returns the contract of the version of Talos, or nil for
// the version of the Talos library.
func versionContract(talosVersion string) (*config.VersionContract, error) {
	if talosVersion == "" {
		return nil, nil //nolint:nilnil // The library takes nil for its own version.
	}

	contract, err := config.ParseContractFromVersion(talosVersion)
	if err != nil {
		return nil, fmt.Errorf("invalid talosVersion: %w", err)
	}

	return contract, nil
}

// rolePatches returns the options that apply the patches of all nodes, of
// the control plane and of the workers.
func rolePatches(cls *Cluster) ([]bundle.Option, error) {
	kinds := []struct {
		kind   PatchKind
		option func([]configpatcher.Patch) bundle.Option
	}{
		{PatchBase, bundle.WithPatch},
		{PatchControlPlane, bundle.WithPatchControlPlane},
		{PatchWorker, bundle.WithPatchWorker},
	}

	options := make([]bundle.Option, 0, len(kinds))

	for _, kind := range kinds {
		var patches []string

		for _, patch := range cls.Patches {
			if patch.Kind == kind.kind {
				patches = append(patches, patchString(patch.Data))
			}
		}

		loaded, err := configpatcher.LoadPatches(patches)
		if err != nil {
			return nil, fmt.Errorf("failed to load patches: %w", err)
		}

		options = append(options, kind.option(loaded))
	}

	return options, nil
}

// generatePool generates the config of the pool called name from the config
// of its role with its pool patches and the label of the pool, which is
// applied last, so that the name of the pool always wins over a pool patch.
func generatePool(cls *Cluster, roleConfig []byte, name string) ([]byte, error) {
	var patches []string

	for _, patch := range cls.Patches {
		if patch.Kind == PatchPool && patch.Pool == name {
			patches = append(patches, patchString(patch.Data))
		}
	}

	labelPatch, err := PoolLabelPatch(name)
	if err != nil {
		return nil, err
	}

	loaded, err := configpatcher.LoadPatches(append(patches, patchString(labelPatch)))
	if err != nil {
		return nil, fmt.Errorf("failed to load patches of pool %s: %w", name, err)
	}

	patched, err := configpatcher.Apply(configpatcher.WithBytes(roleConfig), loaded)
	if err != nil {
		return nil, fmt.Errorf("failed to generate config of pool %s: %w", name, err)
	}

	data, err := patched.Bytes()
	if err != nil {
		return nil, fmt.Errorf("failed to encode config of pool %s: %w", name, err)
	}

	return data, nil
}

// patchString returns the content of a patch for configpatcher.LoadPatches,
// which takes a string without a newline or space for the name of a file.
func patchString(data []byte) string {
	if strings.HasSuffix(string(data), "\n") {
		return string(data)
	}

	return string(data) + "\n"
}

// ParseSecretBundle parses a secret bundle, as talosctl does with the file
// of --with-secrets. It is validated by Generate against the version of
// Talos of a cluster.
func ParseSecretBundle(data []byte) (*secrets.Bundle, error) {
	secretBundle := &secrets.Bundle{Clock: secrets.NewClock()}

	err := yaml.Unmarshal(data, secretBundle)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSecretBundle, err)
	}

	return secretBundle, nil
}

// NewSecretBundle generates a new secret bundle and encodes it, as talosctl
// gen secrets does.
func NewSecretBundle() ([]byte, error) {
	secretBundle, err := secrets.NewBundle(secrets.NewFixedClock(time.Now()), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to generate secret bundle: %w", err)
	}

	data, err := yaml.Marshal(secretBundle)
	if err != nil {
		return nil, fmt.Errorf("failed to encode secret bundle: %w", err)
	}

	return data, nil
}
