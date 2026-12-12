package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
	secretdomain "github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
	"github.com/nicklasfrahm-dev/platform/pkg/talos"
)

const (
	// defaultClusterHome is the directory of the clusters in the platform
	// repository.
	defaultClusterHome = "clusters"
	// clusterHomeFlag is the flag that points to the directory of the
	// clusters.
	clusterHomeFlag = "cluster-home"
)

var (
	errUnknownCluster = errors.New("unknown cluster")
	errBundleExists   = errors.New("another secret bundle was already imported")
	errNoBundle       = errors.New("no secret bundle was imported")
)

// newClusterImportCommand returns the command that imports the secret bundle
// of a cluster into the secret provider of the server.
func newClusterImportCommand(path *string) *cobra.Command {
	var (
		home  string
		file  string
		force bool
	)

	cmd := &cobra.Command{
		Use:   "import CLUSTER",
		Short: "Import the Talos secret bundle of a cluster",
		Long: "Import the Talos secret bundle of CLUSTER from disk into the secret provider of the server, " +
			"which stores it as " + secretdomain.ClusterSecretBundleKey + " in the folder /clusters/CLUSTER of " +
			secretdomain.ClusterEnvironment + ". This is done once for a cluster that was set up with " +
			"`up talos gen` and is not part of its regular lifecycle. Afterwards, the server rolls out the " +
			"directory of the cluster whenever a push changes it, see `up cluster rollout`.\n\n" +
			"The bundle is read from <cluster-home>/CLUSTER/" + talos.SecretBundleFile + " unless --file is set. " +
			"It must be complete and match the certificateAuthority of the " + talos.MetaFile + " of the cluster. " +
			"A different bundle that was already imported is only replaced with --force, as the nodes only " +
			"accept configs of the bundle they were installed with.",
		Example: "  up cluster import prd-cph02\n  up cluster import prd-cph02 --file backup/prd-cph02-secrets.yaml",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return newSession(cmd, *path).importBundle(cmd.Context(), home, args[0], file, force)
		},
	}

	addClusterHomeFlag(cmd, &home)
	cmd.Flags().StringVar(&file, "file", "", "path of the secret bundle (default: <cluster-home>/CLUSTER/secrets.yaml)")
	cmd.Flags().BoolVar(&force, "force", false, "replace another secret bundle that was already imported")

	return cmd
}

// addClusterHomeFlag adds the flag that points to the directory of the
// clusters to cmd.
func addClusterHomeFlag(cmd *cobra.Command, home *string) {
	cmd.Flags().StringVar(home, clusterHomeFlag, defaultClusterHome, "directory that contains the cluster directories")
}

// importBundle imports the secret bundle in file, or in the directory of the
// cluster called name if file is empty, unless another bundle was imported
// and force is false.
func (s *session) importBundle(ctx context.Context, home, name, file string, force bool) error {
	data, err := readBundle(home, name, file)
	if err != nil {
		return err
	}

	err = s.signIn(ctx)
	if err != nil {
		return err
	}

	existing, found, err := s.fetchBundle(ctx, name)
	if err != nil {
		return err
	}

	style := cli.NewStyler(s.Out)

	if found && existing.Spec.Value == string(data) {
		_, err = fmt.Fprintln(s.Out, style.Success("The secret bundle of "+style.Name(name)+" is already imported."))

		return err //nolint:wrapcheck // Writing to the output only fails with it.
	}

	if found && !force {
		return cli.NewError(fmt.Errorf("%w for cluster %q", errBundleExists, name)).WithHint("The nodes of " + name +
			" only accept configs of the bundle they were installed with. Replace it with --force if you are sure.")
	}

	var stored secretdomain.ClusterSecretBundle

	err = s.send(ctx, http.MethodPut, name, secretdomain.SecretValue{Value: string(data)}, &stored)
	if err != nil {
		return err
	}

	version := ""
	if stored.Status.Version > 0 {
		version = ", version " + strconv.Itoa(stored.Status.Version)
	}

	_, err = fmt.Fprintf(s.Out, "%s%s\nRoll it out with %s.\n",
		style.Success("Imported the secret bundle of "+style.Name(name)+"."),
		style.Muted(" ("+stored.Status.Environment+":"+stored.Status.Path+"/"+stored.Status.Key+version+")"),
		style.Command("up cluster rollout "+name))

	return err //nolint:wrapcheck // Writing to the output only fails with it.
}

// readBundle reads the secret bundle in file, or in the directory of the
// cluster called name if file is empty, and checks that it is the complete
// bundle of the cluster.
func readBundle(home, name, file string) ([]byte, error) {
	cls, err := loadCluster(home, name)
	if err != nil {
		return nil, err
	}

	if file == "" {
		file = filepath.Join(cls.Dir, talos.SecretBundleFile)
	}

	data, err := os.ReadFile(file) //nolint:gosec // The file is chosen by the user.
	if errors.Is(err, fs.ErrNotExist) {
		return nil, cli.NewError(err).WithHint("Point --file to the " + talos.SecretBundleFile + " of " + name + ".")
	}

	if err != nil {
		return nil, fmt.Errorf("failed to read secret bundle: %w", err)
	}

	err = talos.ValidateSecretBundle(data, cls.Meta.CertificateAuthority)
	if err != nil {
		return nil, cli.NewError(err).WithHint("Make sure that " + file + " is the secret bundle of " + name + ".")
	}

	return data, nil
}

// loadCluster loads the cluster called name from the directory of the
// clusters.
func loadCluster(home, name string) (*talos.Cluster, error) {
	cls, err := talos.Load(filepath.Join(home, name))
	if errors.Is(err, talos.ErrNoCluster) {
		return nil, cli.NewError(fmt.Errorf("%w %q", errUnknownCluster, name)).
			WithHint("Run up in the root of the platform repository or point --" + clusterHomeFlag +
				" to the directory of the clusters.")
	}

	if err != nil {
		return nil, fmt.Errorf("failed to load cluster %q: %w", name, err)
	}

	return cls, nil
}

// fetchBundle returns the secret bundle of the cluster called name and
// whether one was imported.
func (s *session) fetchBundle(ctx context.Context, name string) (secretdomain.ClusterSecretBundle, bool, error) {
	var bundle secretdomain.ClusterSecretBundle

	err := s.send(ctx, http.MethodGet, name, nil, &bundle)
	if errors.Is(err, client.ErrNotFound) {
		return secretdomain.ClusterSecretBundle{}, false, nil
	}

	if err != nil {
		return secretdomain.ClusterSecretBundle{}, false, err
	}

	return bundle, true, nil
}

// send sends a request with method to the secret bundle of the cluster
// called name and decodes the response into out.
func (s *session) send(ctx context.Context, method, name string, body, out any) error {
	path := "/api/v1/clusters/" + url.PathEscape(name) + "/secret-bundle"

	data, err := s.Send(ctx, s.entry, s.token, method, path, body, "application/json")
	if err != nil {
		if strings.Contains(err.Error(), secretdomain.ErrNotConfigured.Error()) {
			return cli.NewError(err).WithHint("The server has no secret provider, " +
				"set UP_SECRET_MANAGER_PROVIDER on the server.")
		}

		return err
	}

	err = json.Unmarshal(data, out)
	if err != nil {
		return fmt.Errorf("failed to decode secret bundle: %w", err)
	}

	return nil
}
