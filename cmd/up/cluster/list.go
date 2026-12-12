package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	domain "github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
)

// newClusterListCommand returns the command that lists the clusters of the
// platform.
func newClusterListCommand(path *string) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List the clusters of the platform",
		Long: "List the clusters of the server in use with their Kubernetes API endpoint, number of " +
			"nodes, pinned Kubernetes and Talos versions and whether they have OIDC authentication, " +
			"which `up cluster kubeconfig` needs.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return newSession(cmd, *path).list(cmd.Context())
		},
	}
}

// list prints the clusters of the server in use as a table.
func (s *session) list(ctx context.Context) error {
	err := s.signIn(ctx)
	if err != nil {
		return err
	}

	list, err := s.clusters(ctx)
	if err != nil {
		return err
	}

	if len(list.Items) == 0 {
		_, err = fmt.Fprintln(s.Out, "No clusters.")

		return err //nolint:wrapcheck // Writing to the output only fails with it.
	}

	// Escape sequences would break the alignment of the columns, so only the
	// aligned header is styled.
	var buf bytes.Buffer

	table := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0) //nolint:mnd // Column padding.
	_, _ = fmt.Fprintln(table, "NAME\tENDPOINT\tNODES\tKUBERNETES\tTALOS\tOIDC")

	for _, item := range list.Items {
		oidc := "no"
		if item.Spec.OIDC != nil {
			oidc = "yes"
		}

		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n", item.Metadata.Name, item.Spec.Endpoint,
			strconv.Itoa(item.Status.Nodes), item.Spec.KubernetesVersion, item.Spec.TalosVersion, oidc)
	}

	_ = table.Flush()

	header, rows, _ := strings.Cut(buf.String(), "\n")

	_, err = fmt.Fprintf(s.Out, "%s\n%s", cli.NewStyler(s.Out).Muted(header), rows)

	return err //nolint:wrapcheck // Writing to the output only fails with it.
}

// clusters returns the clusters of the server in use.
func (s *session) clusters(ctx context.Context) (domain.ClusterList, error) {
	data, err := s.get(ctx, "/api/v1/clusters", "application/json")
	if err != nil {
		return domain.ClusterList{}, err
	}

	var list domain.ClusterList

	err = json.Unmarshal(data, &list)
	if err != nil {
		return domain.ClusterList{}, fmt.Errorf("failed to decode clusters: %w", err)
	}

	return list, nil
}
