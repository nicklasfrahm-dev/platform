// Package cluster provides `up cluster`, which works with the clusters of the
// platform.
package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/spf13/cobra"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
	domain "github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/talos"
)

// allClusters is the cluster argument of `up cluster kubeconfig` that adds the
// kubeconfigs of all clusters with OIDC authentication.
const allClusters = "all"

// RootCommand returns the commands that work with the clusters of the
// platform.
func RootCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cluster",
		Short: "Work with the clusters of the platform",
		Args:  cobra.NoArgs,
	}

	path := client.AddConfigFlag(cmd.PersistentFlags())

	cmd.AddCommand(newClusterKubeconfigCommand(path), newClusterImportCommand(path), newClusterRolloutCommand(path))

	return cmd
}

// newClusterKubeconfigCommand returns the command that adds the kubeconfigs
// of clusters to the kubeconfig of the user.
func newClusterKubeconfigCommand(path *string) *cobra.Command {
	var kubeconfig string

	cmd := &cobra.Command{
		Use:     "kubeconfig CLUSTER",
		Aliases: []string{"auth"},
		Short:   "Add the kubeconfig of a cluster to your kubeconfig",
		Long: "Add the kubeconfig of the cluster called CLUSTER to your kubeconfig and switch to its " +
			"context. It signs in with OIDC using kubelogin, which kubectl runs as `kubectl oidc-login`. " +
			"With \"" + allClusters + "\", the kubeconfigs of all clusters with OIDC authentication are " +
			"added without switching the context. Like kubectl, the kubeconfig is $KUBECONFIG or " +
			"~/.kube/config, unless --kubeconfig is set. Entries of the same name are replaced.",
		Example: "  up cluster kubeconfig cph02\n  up cluster kubeconfig " + allClusters,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pathOptions := clientcmd.NewDefaultPathOptions()
			pathOptions.LoadingRules.ExplicitPath = kubeconfig

			return newSession(cmd, *path).addKubeconfig(cmd.Context(), args[0], pathOptions)
		},
	}

	cmd.Flags().StringVar(&kubeconfig, "kubeconfig", "",
		"path of the kubeconfig to add the clusters to (default: $KUBECONFIG or ~/.kube/config)")

	return cmd
}

// addKubeconfig adds the kubeconfig of the cluster called name, or of all
// clusters with OIDC authentication, from the server in use to the kubeconfig
// of pathOptions.
func (s *session) addKubeconfig(ctx context.Context, name string, pathOptions *clientcmd.PathOptions) error {
	err := s.signIn(ctx)
	if err != nil {
		return err
	}

	names := []string{name}
	if name == allClusters {
		names, err = s.oidcClusters(ctx)
		if err != nil {
			return err
		}
	}

	if len(names) == 0 {
		_, err = fmt.Fprintln(s.Out, "No cluster has OIDC authentication.")

		return err //nolint:wrapcheck // Writing to the output only fails with it.
	}

	kubeconfig, err := pathOptions.GetStartingConfig()
	if err != nil {
		return fmt.Errorf("failed to load kubeconfig: %w", err)
	}

	for _, clusterName := range names {
		added, err := s.fetchKubeconfig(ctx, clusterName)
		if err != nil {
			return err
		}

		mergeKubeconfig(kubeconfig, added)
	}

	if name != allClusters {
		kubeconfig.CurrentContext = domain.KubeconfigContext(name)
	}

	err = clientcmd.ModifyConfig(pathOptions, *kubeconfig, false)
	if err != nil {
		return fmt.Errorf("failed to write kubeconfig: %w", err)
	}

	return s.report(names, pathOptions.GetDefaultFilename(), name != allClusters)
}

// signIn picks the server in use and gets a token for it.
func (s *session) signIn(ctx context.Context) error {
	cfg, err := client.LoadConfig(s.ConfigPath)
	if err != nil {
		return err
	}

	s.entry, err = cfg.Server("")
	if err != nil {
		return err
	}

	s.token, err = s.BearerToken(ctx, s.entry)

	return err
}

// report tells the user which clusters were added to file and, if switched,
// which context is used.
func (s *session) report(names []string, file string, switched bool) error {
	style := cli.NewStyler(s.Out)

	for _, name := range names {
		_, err := fmt.Fprintln(s.Out, style.Success("Added cluster "+style.Name(name)+" to "+file+"."))
		if err != nil {
			return err //nolint:wrapcheck // Writing to the output only fails with it.
		}
	}

	if !switched {
		return nil
	}

	_, err := fmt.Fprintf(s.Out, "Switched to context %s.\n", style.Name(domain.KubeconfigContext(names[0])))

	return err //nolint:wrapcheck // Writing to the output only fails with it.
}

// oidcClusters returns the names of the clusters with OIDC authentication.
func (s *session) oidcClusters(ctx context.Context) ([]string, error) {
	data, err := s.get(ctx, "/api/v1/clusters", "application/json")
	if err != nil {
		return nil, err
	}

	var list domain.ClusterList

	err = json.Unmarshal(data, &list)
	if err != nil {
		return nil, fmt.Errorf("failed to decode clusters: %w", err)
	}

	var names []string

	for _, item := range list.Items {
		if item.Spec.OIDC != nil {
			names = append(names, item.Metadata.Name)
		}
	}

	return names, nil
}

// fetchKubeconfig returns the kubeconfig of the cluster called name.
func (s *session) fetchKubeconfig(ctx context.Context, name string) (*clientcmdapi.Config, error) {
	data, err := s.get(ctx, "/api/v1/clusters/"+url.PathEscape(name)+"/kubeconfig", "application/yaml")
	if err != nil {
		return nil, err
	}

	kubeconfig, err := clientcmd.Load(data)
	if err != nil {
		return nil, fmt.Errorf("failed to parse kubeconfig of cluster %q: %w", name, err)
	}

	return kubeconfig, nil
}

// get requests path from the cluster API of the server in use. Clusters that
// are missing or have no kubeconfig point to the cluster pages.
func (s *session) get(ctx context.Context, path, accept string) ([]byte, error) {
	data, err := s.Get(ctx, s.entry, s.token, path, accept)
	if errors.Is(err, client.ErrNotFound) {
		return nil, cli.NewError(err).WithHint("See the clusters at " + s.entry.URL + "/app/clusters.")
	}

	return data, err
}

// mergeKubeconfig adds the clusters, users and contexts of src to dst.
// Entries of the same name are replaced in the file that they came from.
func mergeKubeconfig(dst, src *clientcmdapi.Config) {
	upsert(dst.Clusters, src.Clusters, func(c *clientcmdapi.Cluster) *string { return &c.LocationOfOrigin })
	upsert(dst.AuthInfos, src.AuthInfos, func(a *clientcmdapi.AuthInfo) *string { return &a.LocationOfOrigin })
	upsert(dst.Contexts, src.Contexts, func(c *clientcmdapi.Context) *string { return &c.LocationOfOrigin })
}

// upsert adds the entries of src to dst. Replaced entries keep the file they
// came from, which origin points to.
func upsert[T any](dst, src map[string]*T, origin func(*T) *string) {
	for name, entry := range src {
		if existing, ok := dst[name]; ok {
			*origin(entry) = *origin(existing)
		}

		dst[name] = entry
	}
}

// session is the session of the command, which adds its own steps to the
// one of the client.
type session struct {
	*client.Session

	entry client.Server
	token string

	// dial connects to the nodes of a cluster with its talosconfig, or with
	// the Talos client if nil.
	dial func(talosconfig *clientconfig.Config) talos.Dialer
	// pollInterval is how often a node is checked until it is ready, or the
	// default of talos.Applier if zero.
	pollInterval time.Duration
	// readyTimeout bounds how long a node may take to be ready again, or
	// the default of talos.Rollout if zero.
	readyTimeout time.Duration
}

// newSession returns the session of cmd with the client configuration at
// path.
func newSession(cmd *cobra.Command, path string) *session {
	return &session{Session: client.NewSession(cmd, path)}
}
