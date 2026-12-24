// Package task provides `up task`, which creates tasks that change the
// platform repository in pull requests and follows their progress.
package task

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
	domain "github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

// tasksPath is the API path of the tasks.
const tasksPath = "/api/v1/tasks"

// RootCommand returns the commands that manage tasks.
func RootCommand() *cobra.Command {
	var configPath *string

	cmd := &cobra.Command{
		Use:     "task",
		Aliases: []string{"tasks"},
		Short:   "Create tasks and follow their progress",
		Long: "Create tasks, which change the platform repository in a single pull request " +
			"that the server opens in the background, and follow their progress.",
		Args: cobra.NoArgs,
	}

	configPath = client.AddConfigFlag(cmd.PersistentFlags())

	cmd.AddCommand(newCreateCommand(configPath), newStatusCommand(configPath))

	return cmd
}

// createOptions are the flags of the create command.
type createOptions struct {
	taskType    string
	application string
	version     string
	targets     string
}

// createLong describes the types of tasks that the create command creates.
const createLong = "Create a task, which plans its change and opens its pull request in the background, " +
	"or executes its plan for TalosRollout and RegistryCleanup tasks. " +
	"Only one task of a type and application is in progress at a time, while TalosRollout tasks " +
	"of a cluster and RegistryCleanup tasks are queued and run one after another. " +
	"Targets are separated by commas, each a service with an optional key after a colon.\n\n" +
	"ChartUpgrade tasks upgrade the dependencies of the chart named by --application, " +
	"those its targets name or all of them without targets.\n\n" +
	"ChartRelease tasks release the version in charts/ of the chart named by --application " +
	"to the instances of the services their targets name, or to all of its instances " +
	"without targets. The key of a target is the value of the release files that holds " +
	"the version, chart.tag by default. With --version, it releases that version instead " +
	"of the one in charts/ to all instances that deploy another one, so that it can also roll back.\n\n" +
	"TalosRollout tasks roll out the cluster named by --application from the served commit, " +
	"one node after another, without a pull request: nodes that run an older version of Talos " +
	"than its talosVersion are upgraded, then their configs are applied, which changes their " +
	"settings, and a new kubernetesVersion is upgraded one component after another, followed by the " +
	"bootstrap manifests, as talosctl upgrade-k8s does. The server creates them when a push changes the cluster.\n\n" +
	"KubernetesUpgrade and TalosUpgrade tasks bump the version of Kubernetes or Talos that the " +
	"meta.yaml of the cluster named by --application pins by one step, which the TalosRollout of the " +
	"merged pull request rolls out: Kubernetes to the latest release of its next minor version, or of " +
	"its current one, that Talos supports, and Talos to the latest patch of its minor version, or else " +
	"of the next one, which also tags the installer images of the config patches with it.\n\n" +
	"RegistryCleanup tasks apply the cleanup policies that their targets name, or all of them without " +
	"targets, to the artifacts of the registry, with registry as --application. The server creates " +
	"one every UP_CLEANUP_INTERVAL, daily by default.\n\n" +
	"TalosRelease tasks adopt the latest stable Talos release for the Talos overlays under patches/ of " +
	"the organization named by --application, such as nicklasfrahm-dev: they bump the Talos and pkgs " +
	"versions of its talos.json, upgrade talos/pkg/machinery in its installers, recompute their " +
	"vendorHash, upgrade talos/pkg/machinery in the root module, so that up knows which upgrades the " +
	"release supports, and enable auto-merge on the pull request. The server creates one for every " +
	"newer stable Talos release."

// newCreateCommand returns the command that creates a task.
func newCreateCommand(configPath *string) *cobra.Command {
	opts := &createOptions{}

	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a task",
		Long:  createLong,
		Example: "  up task create --type ChartUpgrade --application dex\n" +
			"  up task create --type ChartUpgrade --application dex --targets postgresql\n" +
			"  up task create --type ChartRelease --application envoy-gateway\n" +
			"  up task create --type ChartRelease --application cert-manager " +
			"--targets cert-manager,envoy-gateway:image.tag\n" +
			"  up task create --type ChartRelease --application cert-manager --version 1.19.1\n" +
			"  up task create --type TalosRollout --application prd-cph02\n" +
			"  up task create --type KubernetesUpgrade --application prd-cph02\n" +
			"  up task create --type TalosUpgrade --application prd-cph02\n" +
			"  up task create --type TalosRelease --application nicklasfrahm-dev",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			targets, err := domain.ParseTargets(opts.targets)
			if err != nil {
				return cli.NewError(err).WithHint("Separate targets by commas, such as " +
					"cert-manager,envoy-gateway:image.tag.")
			}

			spec := domain.TaskSpec{
				Type:        domain.TaskType(opts.taskType),
				Application: opts.application,
				Version:     opts.version,
				Targets:     targets,
			}

			return newSession(cmd, *configPath).create(cmd.Context(), spec)
		},
	}

	flags := cmd.Flags()
	flags.StringVarP(&opts.taskType, "type", "t", "",
		"type of the task, ChartUpgrade, ChartRelease, TalosRollout, KubernetesUpgrade, TalosUpgrade or "+
			"TalosRelease (required)")
	flags.StringVarP(&opts.application, "application", "a", "",
		"chart that the task upgrades or releases, cluster it rolls out or upgrades, or organization "+
			"under patches/ it upgrades (required)")
	flags.StringVar(&opts.version, "version", "",
		"version that a ChartRelease task releases instead of the one in charts/")
	flags.StringVar(&opts.targets, "targets", "", "targets, such as cert-manager,envoy-gateway:image.tag")

	_ = cmd.MarkFlagRequired("type")
	_ = cmd.MarkFlagRequired("application")

	return cmd
}

// newStatusCommand returns the command that prints the status of a task.
func newStatusCommand(configPath *string) *cobra.Command {
	return &cobra.Command{
		Use:   "status ID",
		Short: "Print the status of a task",
		Long:  "Print the phase of a task, its pull request once it has been opened, and why it failed if it did.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return newSession(cmd, *configPath).status(cmd.Context(), args[0])
		},
	}
}

// session is the session of a task command.
type session struct {
	*client.Session
}

func newSession(cmd *cobra.Command, configPath string) *session {
	return &session{Session: client.NewSession(cmd, configPath)}
}

func (s *session) create(ctx context.Context, spec domain.TaskSpec) error {
	var created domain.Task

	err := s.send(ctx, http.MethodPost, tasksPath, domain.CreateTaskRequest{Spec: spec}, &created)
	if err != nil {
		return err
	}

	style := cli.NewStyler(s.Out)

	_, err = fmt.Fprintf(s.Out, "%s\n%s\n",
		style.Success("Created task "+style.Name(created.Metadata.Name)+"."),
		style.Muted("It opens its pull request in the background. Follow it with ")+
			style.Command("up task status "+created.Metadata.Name)+style.Muted("."))

	return err //nolint:wrapcheck // Writing to the output only fails with it.
}

func (s *session) status(ctx context.Context, id string) error {
	var status domain.TaskStatus

	err := s.send(ctx, http.MethodGet, tasksPath+"/"+url.PathEscape(id)+"/status", nil, &status)
	if err != nil {
		return err
	}

	var out strings.Builder

	fmt.Fprintf(&out, "Phase:         %s\n", status.Phase)

	if pull := status.PullRequest; pull != nil {
		fmt.Fprintf(&out, "Pull request:  %s (%s)\n", pull.Url, pull.State)
	}

	if commit := status.Commit; commit != nil {
		fmt.Fprintf(&out, "Commit:        %s (%s)\n", cmp.Or(commit.Url, commit.Sha), commit.Title)
	}

	if len(status.Steps) > 0 {
		fmt.Fprintln(&out, "Steps:")

		for _, step := range status.Steps {
			fmt.Fprintf(&out, "  %-10s %-15s %s\n", step.Phase, step.Name, step.Target)
		}
	}

	if status.Message != "" {
		fmt.Fprintf(&out, "Message:       %s\n", status.Message)
	}

	fmt.Fprintf(&out, "Updated:       %s\n", status.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z"))

	_, err = fmt.Fprint(s.Out, out.String())

	return err //nolint:wrapcheck // Writing to the output only fails with it.
}

// send signs in to the server in use, sends a request with method to path
// and decodes a successful response into out.
func (s *session) send(ctx context.Context, method, path string, body, out any) error {
	cfg, err := client.LoadConfig(s.ConfigPath)
	if err != nil {
		return err
	}

	entry, err := cfg.Server("")
	if err != nil {
		return err
	}

	token, err := s.BearerToken(ctx, entry)
	if err != nil {
		return err
	}

	data, err := s.Send(ctx, entry, token, method, path, body, "application/json")
	if err != nil {
		return err
	}

	err = json.Unmarshal(data, out)
	if err != nil {
		return fmt.Errorf("failed to decode response: %w", err)
	}

	return nil
}
