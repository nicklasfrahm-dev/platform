// Package upgrade provides `up upgrade`, which installs the latest stable
// release of up, and the check for a newer release during every command.
package upgrade

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/pkg/selfupdate"
	"github.com/nicklasfrahm-dev/platform/pkg/version"
)

// binaryName is the name of the binary and the prefix of its release assets.
const binaryName = "up"

// versionCheckTimeout bounds the check for a newer release during every
// command, so that it never noticeably delays the command.
const versionCheckTimeout = time.Second

// NewUpdater returns the client of the releases of up on GitHub.
func NewUpdater() *selfupdate.Client {
	return selfupdate.NewClient(
		selfupdate.DefaultAPIURL,
		selfupdate.DefaultRepository,
		binaryName+"/"+version.String(),
		&http.Client{},
	)
}

// assetName returns the name of the release asset of this OS and
// architecture, such as up-linux-amd64.
func assetName() string {
	return selfupdate.AssetName(binaryName, runtime.GOOS, runtime.GOARCH)
}

// installPath returns where up is installed, which is ~/.local/bin/up.
func installPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to find home directory: %w", err)
	}

	return filepath.Join(home, ".local", "bin", binaryName), nil
}

// RootCommand returns the command that installs the latest stable release of
// up.
func RootCommand() *cobra.Command {
	return newCommand(NewUpdater())
}

// newCommand returns the command that installs the latest stable release of
// up found by updater.
func newCommand(updater *selfupdate.Client) *cobra.Command {
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Install the latest stable release of up",
		Long: "Install the latest stable release of up to ~/.local/bin/up and show what changed since the " +
			"current version.",
		Args: cobra.NoArgs,
		// Checking for a newer release after an upgrade would compare the
		// release with the version of the replaced binary.
		Annotations: map[string]string{SkipVersionCheck: "true"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			if dryRun {
				return preview(ctx, cmd.OutOrStdout(), updater, version.String())
			}

			path, err := installPath()
			if err != nil {
				return err
			}

			return upgrade(ctx, cmd.ErrOrStderr(), updater, version.String(), path)
		},
	}

	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show what changed in the latest release without installing it")

	return cmd
}

// upgrade installs the latest stable release of up to path, unless it is
// the current version, and reports the progress and the changes to out.
func upgrade(ctx context.Context, out io.Writer, updater *selfupdate.Client, current, path string) error {
	releases, err := listReleases(ctx, out, updater)
	if err != nil {
		return err
	}

	release := releases[0]
	style := cli.NewStyler(out)

	if current == release.Tag {
		printLatest(out, style, current)

		return nil
	}

	_, _ = fmt.Fprintf(out, "Upgrading up %s → %s\n", style.Muted(current), style.Bold(release.Tag))

	// The bar redraws its line, which only works on a terminal.
	var (
		bar      *selfupdate.ProgressBar
		progress io.Writer
	)

	if cli.IsTerminal(out) {
		var opts []selfupdate.Option
		if style.Color {
			opts = append(opts, selfupdate.WithRenderer(style.Progress))
		}

		bar = selfupdate.NewProgressBar(out, release.Asset.Size, opts...)
		progress = bar
	}

	err = updater.Install(ctx, release.Asset, path, progress)

	if bar != nil {
		bar.Finish()
	}

	if err != nil {
		return fmt.Errorf("failed to upgrade: %w", err)
	}

	_, _ = fmt.Fprintln(out, style.Success("Installed up "+style.Bold(release.Tag)+" to "+homePath(path)+"."))

	printNotes(out, style, release, selfupdate.NotesSince(releases, current))

	return nil
}

// preview shows on out what changed in the latest stable release of up since
// current, without installing it.
func preview(ctx context.Context, out io.Writer, updater *selfupdate.Client, current string) error {
	releases, err := listReleases(ctx, out, updater)
	if err != nil {
		return err
	}

	release := releases[0]
	style := cli.NewStyler(out)

	if current == release.Tag {
		printLatest(out, style, current)

		return nil
	}

	_, _ = fmt.Fprintf(out, "A new release of up is available: %s → %s\n", style.Muted(current), style.Bold(release.Tag))

	printNotes(out, style, release, selfupdate.NotesSince(releases, current))

	_, _ = fmt.Fprintf(out, "\nRun %s to install it.\n", style.Command("up upgrade"))

	return nil
}

// listReleases lists the stable releases of up, the latest first, while a
// spinner shows that they are being checked.
func listReleases(ctx context.Context, out io.Writer, updater *selfupdate.Client) ([]selfupdate.Release, error) {
	spin := cli.StartSpinner(out, "", "Checking for the latest release of up")
	defer spin.Stop("")

	releases, err := updater.Releases(ctx, assetName())
	if err != nil {
		return nil, fmt.Errorf("failed to find the latest release: %w", err)
	}

	return releases, nil
}

// printLatest tells on out that current is the latest release of up.
func printLatest(out io.Writer, style cli.Styler, current string) {
	_, _ = fmt.Fprintln(out, style.Success("up "+style.Bold(current)+" is already the latest release."))
}

// printNotes shows the features and bug fixes of notes on out, followed by a
// link to the release notes of release.
func printNotes(out io.Writer, style cli.Styler, release selfupdate.Release, notes selfupdate.Notes) {
	printChanges(out, style, "Features", notes.Features)
	printChanges(out, style, "Bug fixes", notes.Fixes)

	if release.URL != "" {
		_, _ = fmt.Fprintf(out, "\n%s %s\n", style.Muted("Release notes:"), style.Link(release.URL))
	}
}

// printChanges shows changes on out as a list below title. It shows nothing
// if there are no changes.
func printChanges(out io.Writer, style cli.Styler, title string, changes []selfupdate.Change) {
	if len(changes) == 0 {
		return
	}

	_, _ = fmt.Fprintf(out, "\n%s\n", style.Bold(title))

	for _, change := range changes {
		_, _ = fmt.Fprintf(out, "  • %s\n", formatChange(style, change))
	}
}

// formatChange renders a change as one line. The scope is shown unless it is
// up itself, and the pull request trails the description.
func formatChange(style cli.Styler, change selfupdate.Change) string {
	line := change.Description

	if change.Scope != "" && change.Scope != binaryName {
		line = style.Bold(change.Scope+":") + " " + line
	}

	if change.PullRequest != "" {
		line += " " + style.Muted("("+change.PullRequest+")")
	}

	return line
}

// homePath abbreviates the home directory at the start of path with ~.
func homePath(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}

	rel, ok := strings.CutPrefix(path, home+string(filepath.Separator))
	if !ok {
		return path
	}

	return filepath.Join("~", rel)
}

// SkipVersionCheck is the annotation of commands that do not check for a
// newer release, which also applies to their subcommands.
const SkipVersionCheck = "up/skip-version-check"

// VersionCheck is a check for a stable release newer than the current
// version, which runs in the background while a command runs.
type VersionCheck struct {
	current string
	done    chan struct{}
	release selfupdate.Release
	err     error
}

// StartVersionCheck starts to check for a stable release newer than current in
// the background while root runs the command of args. The check gives up after
// versionCheckTimeout, so that it never noticeably delays the command. It
// returns nil if the command skips the check with SkipVersionCheck.
func StartVersionCheck(
	ctx context.Context, root *cobra.Command, args []string, updater *selfupdate.Client, current string,
) *VersionCheck {
	if skipsVersionCheck(root, args) {
		return nil
	}

	check := &VersionCheck{current: current, done: make(chan struct{})}

	ctx, cancel := context.WithTimeout(ctx, versionCheckTimeout)

	go func() {
		defer close(check.done)
		defer cancel()

		check.release, check.err = updater.Latest(ctx, assetName())
	}()

	return check
}

// skipsVersionCheck reports whether the command of args, or one of its
// parents, skips the check for a newer release.
func skipsVersionCheck(root *cobra.Command, args []string) bool {
	// Shells request completions on every press of tab, which the check would
	// only slow down.
	if len(args) > 0 && (args[0] == cobra.ShellCompRequestCmd || args[0] == cobra.ShellCompNoDescRequestCmd) {
		return true
	}

	cmd, _, err := root.Find(args)
	if err != nil {
		return false
	}

	for ; cmd != nil; cmd = cmd.Parent() {
		if _, ok := cmd.Annotations[SkipVersionCheck]; ok {
			return true
		}
	}

	return false
}

// Report waits for the check to finish and recommends `up upgrade` on out if
// a newer release is available. It does nothing if check is nil or the latest
// release could not be found.
func (check *VersionCheck) Report(out io.Writer) {
	if check == nil {
		return
	}

	<-check.done

	if check.err != nil || !selfupdate.Newer(check.current, check.release.Tag) {
		return
	}

	style := cli.NewStyler(out)
	_, _ = fmt.Fprintf(out,
		"\nA new release of up is available: %s → %s\nRun %s to install it.\n",
		style.Muted(check.current), style.Bold(check.release.Tag), style.Command("up upgrade"))
}
