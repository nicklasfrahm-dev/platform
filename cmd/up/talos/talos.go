// Package talos provides `up talos`, which generates the Talos configs of the
// clusters of the platform and applies them to their nodes.
package talos

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/talos"
)

// defaultClusterHome is the directory of the clusters in the platform
// repository.
const defaultClusterHome = "clusters"

// clusterHomeFlag is the flag that points to the directory of the clusters.
const clusterHomeFlag = "cluster-home"

// indents of the lines of a node and of the details below a failed step.
const (
	nodeIndent    = "  "
	detailsIndent = "    "
)

var errNodesFailed = errors.New("nodes failed")

// RootCommand returns the commands that manage the Talos clusters of the
// platform.
func RootCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "talos",
		Short: "Generate and apply the Talos configs of the clusters",
		Long: "Generate the Talos machine configs of the clusters of the platform and apply them to their " +
			"nodes with talosctl. A cluster is a directory, such as clusters/cph02, with a meta.yaml that " +
			"describes its pools of nodes, the config patches in patches/ and the secret bundle secrets.yaml.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}

	home := cmd.PersistentFlags().String(clusterHomeFlag, defaultClusterHome,
		"directory that contains the cluster directories")

	cmd.AddCommand(newTalosGenCommand(home), newTalosApplyCommand(home))

	return cmd
}

// newTalosGenCommand returns the command that generates the configs of a
// cluster.
func newTalosGenCommand(home *string) *cobra.Command {
	return &cobra.Command{
		Use:   "gen CLUSTER",
		Short: "Generate the Talos configs of a cluster",
		Long: "Generate the Talos machine config of every pool of CLUSTER to gen/<pool>.yaml and its " +
			"talosconfig to the cluster directory. The secret bundle is generated if it does not exist yet.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			return newTalosSession(cmd, *home).generate(ctx, args[0])
		},
	}
}

// newTalosApplyCommand returns the command that applies the configs of a
// cluster to its nodes.
func newTalosApplyCommand(home *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "apply CLUSTER",
		Short: "Apply the Talos configs of a cluster to its nodes",
		Long: "Apply the generated config of its pool to every node of CLUSTER, one after another. Nodes " +
			"that reject the config are retried in maintenance mode, which is how new nodes are installed. " +
			"With --reboot, every node is rebooted and must be ready in Kubernetes before the next one is " +
			"applied, which uses the current context of kubectl.",
		Args: cobra.ExactArgs(1),
	}

	reboot := cmd.Flags().Bool("reboot", false, "reboot every node and wait until it is ready")

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()

		return newTalosSession(cmd, *home).apply(ctx, args[0], *reboot)
	}

	return cmd
}

// talosSession runs the commands of `up talos`.
type talosSession struct {
	out    io.Writer
	style  cli.Styler
	runner talos.Runner
	// home is the directory of the clusters.
	home string
	// pollInterval is how often a rebooted node is checked, or the default
	// of talos.Applier if zero.
	pollInterval time.Duration
	// lookPath returns an error if a command is not installed.
	lookPath func(names ...string) error
}

func newTalosSession(cmd *cobra.Command, home string) *talosSession {
	return &talosSession{
		out:      cmd.OutOrStdout(),
		style:    cli.NewStyler(cmd.OutOrStdout()),
		runner:   talos.ExecRunner{},
		home:     home,
		lookPath: talos.LookPath,
	}
}

// generate generates the configs of the cluster called name.
func (t *talosSession) generate(ctx context.Context, name string) error {
	cls, err := t.prepare(name, "talosctl")
	if err != nil {
		return err
	}

	t.printf("Generating Talos configs for %s%s\n\n", t.style.Name(cls.Meta.Name), t.style.Muted(versions(cls.Meta)))

	generator := &talos.Generator{Runner: t.runner}

	var secrets string

	err = t.step("Preparing secret bundle", func(*cli.Spinner) (string, error) {
		path, created, err := generator.EnsureSecretBundle(ctx, cls)
		if err != nil {
			return "", err //nolint:wrapcheck // The generator describes its errors.
		}

		secrets = path
		if created {
			return "Generated secret bundle " + path, nil
		}

		return "Reused secret bundle " + path, nil
	})
	if err != nil {
		return err
	}

	base, err := t.generateBase(ctx, generator, cls, secrets)
	if err != nil {
		return err
	}

	defer func() { _ = base.Close() }()

	err = t.generatePools(ctx, generator, cls, base)
	if err != nil {
		return err
	}

	t.printf("\n%s\nRun %s to apply them.\n",
		t.style.Success("Generated configs for "+t.style.Name(cls.Meta.Name)+"."),
		t.style.Command(t.command("apply", cls.Meta.Dir)))

	return nil
}

// generateBase generates the base configs of the cluster and installs its
// talosconfig.
func (t *talosSession) generateBase(ctx context.Context, generator *talos.Generator, cls *talos.Cluster,
	secrets string,
) (*talos.Base, error) {
	var base *talos.Base

	err := t.step("Generating base configs", func(*cli.Spinner) (string, error) {
		generated, err := generator.GenerateBase(ctx, cls, secrets)
		if err != nil {
			return "", err //nolint:wrapcheck // The generator describes its errors.
		}

		base = generated

		return "Generated base configs" + t.style.Muted(" with "+count(basePatches(cls), "patch", "patches")), nil
	})
	if err != nil {
		return nil, err
	}

	err = t.step("Installing talosconfig", func(*cli.Spinner) (string, error) {
		err := generator.Install(cls, base)
		if err != nil {
			return "", err //nolint:wrapcheck // The generator describes its errors.
		}

		return "Installed " + filepath.Join(cls.Dir, talos.TalosconfigFile), nil
	})
	if err != nil {
		_ = base.Close()

		return nil, err
	}

	return base, nil
}

// basePatches returns the number of patches of the base configs, as the pool
// patches are applied to the configs of the pools instead.
func basePatches(cls *talos.Cluster) int {
	patches := 0

	for _, patch := range cls.Patches {
		if patch.Kind != talos.PatchPool {
			patches++
		}
	}

	return patches
}

// generatePools generates the config of every pool of the cluster.
func (t *talosSession) generatePools(ctx context.Context, generator *talos.Generator, cls *talos.Cluster,
	base *talos.Base,
) error {
	width := 0
	for _, pool := range cls.Meta.Pools {
		width = max(width, len(cls.ConfigPath(pool.Name)))
	}

	for _, pool := range cls.Meta.Pools {
		path := cls.ConfigPath(pool.Name)

		err := t.step("Generating "+path, func(*cli.Spinner) (string, error) {
			_, err := generator.GeneratePool(ctx, cls, base, pool)
			if err != nil {
				return "", err //nolint:wrapcheck // The generator describes its errors.
			}

			// The path is padded before it is styled, as escape sequences
			// would break the alignment.
			return fmt.Sprintf("Generated %-*s", width, path) +
				t.style.Muted("  "+pool.Role+", "+count(len(pool.Nodes), "node", "nodes")), nil
		})
		if err != nil {
			return err
		}
	}

	return nil
}

// apply applies the configs of the cluster called name to its nodes and
// reboots them if reboot is true.
func (t *talosSession) apply(ctx context.Context, name string, reboot bool) error {
	commands := []string{"talosctl"}
	if reboot {
		commands = append(commands, "kubectl")
	}

	cls, err := t.prepare(name, commands...)
	if err != nil {
		return err
	}

	talosconfig, err := cls.Talosconfig()
	if err != nil {
		return cli.NewError(err).WithHint("Generate it with `" + t.command("gen", cls.Meta.Dir) + "`.")
	}

	action := "Applying Talos configs to %s\n\n"
	if reboot {
		action = "Applying Talos configs to %s and rebooting its nodes\n\n"
	}

	t.printf(action, t.style.Name(cls.Meta.Name))

	nodes := &nodeApplier{
		session: t,
		cluster: cls,
		applier: &talos.Applier{Runner: t.runner, Talosconfig: talosconfig, PollInterval: t.pollInterval},
		reboot:  reboot,
		width:   labelWidths(cls.Meta.Pools),
	}

	failed, missing := 0, false

	for _, pool := range cls.Meta.Pools {
		t.printf("%s\n", poolHeader(t.style, pool))

		poolFailed, poolMissing := nodes.applyPool(ctx, pool)
		failed += poolFailed
		missing = missing || poolMissing
	}

	t.printf("\n")

	if failed > 0 {
		err := cli.NewError(fmt.Errorf("%d of %d %w", failed, cls.Nodes(), errNodesFailed))
		if missing {
			return err.WithHint("Generate the missing configs with `" + t.command("gen", cls.Meta.Dir) + "`.")
		}

		return err
	}

	t.printf("%s\n", t.style.Success(
		fmt.Sprintf("Applied configs to %s of %s.", count(cls.Nodes(), "node", "nodes"), t.style.Name(cls.Meta.Name))))

	return nil
}

// nodeApplier applies the configs of a cluster to its nodes.
type nodeApplier struct {
	session *talosSession
	cluster *talos.Cluster
	applier *talos.Applier
	reboot  bool
	// width are the widths of the names and hosts of the nodes, which are
	// aligned.
	width [2]int
}

// applyPool applies the config of pool to its nodes. It returns the number
// of nodes that failed and whether the config of the pool is missing.
func (n *nodeApplier) applyPool(ctx context.Context, pool cluster.MetaPool) (int, bool) {
	session := n.session
	path := n.cluster.ConfigPath(pool.Name)

	config, err := os.ReadFile(path) //nolint:gosec // The cluster directory is chosen by the user.
	if err != nil {
		missing := errors.Is(err, fs.ErrNotExist)

		problem := "cannot read " + path
		if missing {
			problem = "missing " + path
		}

		for _, node := range pool.Nodes {
			session.printf("%s%s\n", nodeIndent, session.style.Failure(n.label(node)+"  "+problem))
		}

		return len(pool.Nodes), missing
	}

	failed := 0

	for _, node := range pool.Nodes {
		err := n.applyNode(ctx, config, node)
		if err != nil {
			failed++
		}
	}

	return failed, false
}

// applyNode applies the config of its pool to node and reboots it if
// requested.
func (n *nodeApplier) applyNode(ctx context.Context, config []byte, node cluster.MetaNode) error {
	label := n.label(node)
	status := func(text string) string { return label + "  " + n.session.style.Muted(text) }

	return n.session.nodeStep(status("applying"), func(spin *cli.Spinner) (string, error) {
		maintenance, err := n.applier.Apply(ctx, node.Host, talos.NodeConfig(config, n.cluster.Hostname(node)))
		if err != nil {
			return "", err //nolint:wrapcheck // The applier describes its errors.
		}

		outcome := "applied"
		if maintenance {
			outcome = "applied in maintenance mode"
		}

		if !n.reboot {
			return label + "  " + outcome, nil
		}

		start := time.Now()

		ctx, cancel := context.WithTimeout(ctx, talos.ReadyTimeout)
		defer cancel()

		spin.Update(status("rebooting"))

		err = n.applier.Reboot(ctx, node.Host)
		if err != nil {
			return "", err //nolint:wrapcheck // The applier describes its errors.
		}

		spin.Update(status("waiting for Talos"))

		err = n.applier.WaitTalos(ctx, node.Host)
		if err != nil {
			return "", err //nolint:wrapcheck // The applier describes its errors.
		}

		if node.Name != "" {
			spin.Update(status("waiting for Kubernetes"))

			err = n.applier.WaitKubernetes(ctx, node.Name)
			if err != nil {
				return "", err //nolint:wrapcheck // The applier describes its errors.
			}
		}

		return label + "  " + outcome + ", rebooted and ready after " +
			time.Since(start).Round(time.Second).String(), nil
	})
}

// label returns the name and the host of node, aligned with the other nodes.
// Nodes without a name are only known by their host.
func (n *nodeApplier) label(node cluster.MetaNode) string {
	name := node.Name
	if name == "" {
		name = "-"
	}

	// The fields are padded before they are styled, as escape sequences would
	// break the alignment.
	return n.session.style.Bold(fmt.Sprintf("%-*s", n.width[0], name)) + "  " +
		fmt.Sprintf("%-*s", n.width[1], node.Host)
}

// poolHeader returns the name of pool and its role, unless the pool is named
// after it.
func poolHeader(style cli.Styler, pool cluster.MetaPool) string {
	if pool.Name == pool.Role {
		return style.Bold(pool.Name)
	}

	return style.Bold(pool.Name) + " " + style.Muted(pool.Role)
}

// labelWidths returns the widths of the longest name and host of the nodes.
func labelWidths(pools []cluster.MetaPool) [2]int {
	width := [2]int{1, 0}

	for _, pool := range pools {
		for _, node := range pool.Nodes {
			width[0] = max(width[0], len(node.Name))
			width[1] = max(width[1], len(node.Host))
		}
	}

	return width
}

// prepare checks that the commands are installed and loads the cluster
// called name.
func (t *talosSession) prepare(name string, commands ...string) (*talos.Cluster, error) {
	err := t.lookPath(commands...)
	if err != nil {
		return nil, cli.NewError(err).WithHint("Install it and make sure that it is in your PATH.")
	}

	cls, err := talos.Load(filepath.Join(t.home, name))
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

var errUnknownCluster = errors.New("unknown cluster")

// step shows text with a spinner while run runs. Afterwards, the line shows
// the outcome that run returns or, if it fails, the last text of the spinner
// as failed, followed by the output of the failed command. The error is
// returned to be reported by the caller.
func (t *talosSession) step(text string, run func(*cli.Spinner) (string, error)) error {
	return t.runStep("", text, false, run)
}

// nodeStep is a step of a node, which also shows why it failed, as the nodes
// that follow are applied regardless.
func (t *talosSession) nodeStep(text string, run func(*cli.Spinner) (string, error)) error {
	return t.runStep(nodeIndent, text, true, run)
}

func (t *talosSession) runStep(indent, text string, reason bool, run func(*cli.Spinner) (string, error)) error {
	spin := cli.StartSpinner(t.out, indent, text)

	outcome, err := run(spin)
	if err == nil {
		spin.Stop(t.style.Success(outcome))

		return nil
	}

	spin.Stop(t.style.Failure(spin.Status()))

	if reason {
		t.printf("%s", t.style.Output(cli.Sentence(err.Error()), indent+detailsIndent))
	}

	cmdErr, ok := errors.AsType[*talos.CommandError](err)
	if ok && cmdErr.Output != "" {
		t.printf("%s", t.style.Output(cmdErr.Output, indent+detailsIndent))
	}

	return err
}

// command returns the command line of `up talos` with sub for the cluster,
// with the directory of the clusters if it is not the default.
func (t *talosSession) command(sub, cluster string) string {
	line := "up talos " + sub + " " + cluster
	if t.home != defaultClusterHome {
		line += " --" + clusterHomeFlag + " " + t.home
	}

	return line
}

func (t *talosSession) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(t.out, format, args...)
}

// versions returns the pinned versions of a cluster in parentheses, or an
// empty string if none are pinned.
func versions(meta cluster.Meta) string {
	var pinned []string

	if meta.TalosVersion != "" {
		pinned = append(pinned, "Talos "+meta.TalosVersion)
	}

	if meta.KubernetesVersion != "" {
		pinned = append(pinned, "Kubernetes "+meta.KubernetesVersion)
	}

	if len(pinned) == 0 {
		return ""
	}

	return " (" + strings.Join(pinned, ", ") + ")"
}

// count returns n with the singular or plural of a noun.
func count(n int, singular, plural string) string {
	if n == 1 {
		return "1 " + singular
	}

	return strconv.Itoa(n) + " " + plural
}
