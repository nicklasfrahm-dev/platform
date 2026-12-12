package cluster

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	domain "github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/talos"
)

// indents of the lines of a node and of the output below a failed step.
const (
	nodeIndent    = "  "
	detailsIndent = "    "
)

// newClusterRolloutCommand returns the command that generates the configs
// of a cluster and applies them to its nodes.
func newClusterRolloutCommand(path *string) *cobra.Command {
	var home string

	cmd := &cobra.Command{
		Use:   "rollout CLUSTER",
		Short: "Generate the Talos configs of a cluster and apply them to its nodes",
		Long: "Generate the Talos machine configs of CLUSTER from its directory and the secret bundle that " +
			"was imported with `up cluster import`, and apply them to its nodes, one after another. Every " +
			"node must be ready again before the next one is touched, and the rollout stops at the first " +
			"node that fails or does not become ready, leaving the nodes after it alone. Nodes " +
			"are never rebooted: changes that need a reboot take effect with the next one, such as with " +
			"`up talos apply --reboot`. The secret bundle, the configs and the talosconfig only exist " +
			"in memory and are never written to disk.\n\n" +
			"The server rolls out a cluster whenever a push changes its directory, so this is meant to roll " +
			"out changes that are not pushed yet, or to retry a rollout that failed.",
		Example: "  up cluster rollout prd-cph02",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			return newSession(cmd, *path).rollout(ctx, home, args[0])
		},
	}

	addClusterHomeFlag(cmd, &home)

	return cmd
}

// rollout rolls out the cluster called name from its directory with the
// secret bundle that was imported for it.
func (s *session) rollout(ctx context.Context, home, name string) error {
	cls, err := loadCluster(home, name)
	if err != nil {
		return err
	}

	err = s.signIn(ctx)
	if err != nil {
		return err
	}

	bundle, found, err := s.fetchBundle(ctx, name)
	if err != nil {
		return err
	}

	if !found {
		return cli.NewError(fmt.Errorf("%w for cluster %q", errNoBundle, name)).
			WithHint("Import it with `up cluster import " + name + "`.")
	}

	progress := newRolloutProgress(s, cls)

	s.printf("Rolling out %s\n\n", progress.style.Name(cls.Meta.Name))

	rollout := &talos.Rollout{
		Dial: s.dial, PollInterval: s.pollInterval, ReadyTimeout: s.readyTimeout, Hooks: progress.hooks(),
	}

	_, err = rollout.Run(ctx, name, os.DirFS(cls.Dir), []byte(bundle.Spec.Value))

	progress.stop(err)

	if err != nil {
		return cli.NewError(err)
	}

	s.printf("\n%s\n", progress.style.Success(
		"Rolled out configs to "+count(cls.Nodes(), "node", "nodes")+" of "+progress.style.Name(cls.Meta.Name)+"."))

	return nil
}

// rolloutProgress shows the progress of a rollout: a spinner while the
// configs are generated and one for every node while its config is applied.
type rolloutProgress struct {
	session *session
	style   cli.Styler
	nodes   int
	// width are the widths of the names and hosts of the nodes, which are
	// aligned.
	width [2]int

	spin *cli.Spinner
	// pool is the pool of the node that is applied.
	pool string
}

func newRolloutProgress(sess *session, cls *talos.Cluster) *rolloutProgress {
	progress := &rolloutProgress{session: sess, style: cli.NewStyler(sess.Out), nodes: cls.Nodes(), width: [2]int{1, 0}}

	for _, pool := range cls.Meta.Pools {
		for _, node := range pool.Nodes {
			progress.width[0] = max(progress.width[0], len(node.Name))
			progress.width[1] = max(progress.width[1], len(node.Host))
		}
	}

	progress.spin = cli.StartSpinner(sess.Out, "", "Generating configs")

	return progress
}

func (p *rolloutProgress) hooks() talos.RolloutHooks {
	return talos.RolloutHooks{
		Generated: func(*talos.Cluster) {
			p.spin.Stop(p.style.Success("Generated configs") + p.style.Muted(" for "+count(p.nodes, "node", "nodes")))
			p.spin = nil
		},
		Applying: func(pool domain.MetaPool, node domain.MetaNode) {
			if pool.Name != p.pool {
				p.pool = pool.Name
				p.session.printf("%s\n", p.style.Bold(pool.Name)+" "+p.style.Muted(pool.Role))
			}

			p.spin = cli.StartSpinner(p.session.Out, nodeIndent, p.label(node)+"  "+p.style.Muted("applying"))
		},
		Waiting: func(_ domain.MetaPool, node domain.MetaNode) {
			p.spin.Update(p.label(node) + "  " + p.style.Muted("waiting until ready"))
		},
		Applied: func(result talos.NodeResult) {
			label := p.label(result.Node)

			switch {
			case result.Err != nil:
				p.spin.Stop(p.style.Failure(label + "  failed"))
				p.details(result.Err, nodeIndent+detailsIndent)
			case result.Maintenance:
				p.spin.Stop(p.style.Success(label + "  applied in maintenance mode, ready"))
			default:
				p.spin.Stop(p.style.Success(label + "  applied, ready"))
			}

			p.spin = nil
		},
	}
}

// stop stops the spinner of a step that did not finish because the rollout
// failed with err, and shows why.
func (p *rolloutProgress) stop(err error) {
	if p.spin == nil {
		return
	}

	p.spin.Stop(p.style.Failure(p.spin.Status()))
	p.spin = nil

	if err != nil {
		p.details(err, detailsIndent)
	}
}

// details shows why a step failed with err.
func (p *rolloutProgress) details(err error, indent string) {
	p.session.printf("%s", p.style.Output(cli.Sentence(err.Error()), indent))
}

// label returns the name and the host of node, aligned with the other nodes.
// Nodes without a name are only known by their host.
func (p *rolloutProgress) label(node domain.MetaNode) string {
	name := node.Name
	if name == "" {
		name = "-"
	}

	// The fields are padded before they are styled, as escape sequences would
	// break the alignment.
	return p.style.Bold(fmt.Sprintf("%-*s", p.width[0], name)) + "  " + fmt.Sprintf("%-*s", p.width[1], node.Host)
}

func (s *session) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(s.Out, format, args...)
}

// count returns n with the singular or plural of a noun.
func count(n int, singular, plural string) string {
	if n == 1 {
		return "1 " + singular
	}

	return strconv.Itoa(n) + " " + plural
}
