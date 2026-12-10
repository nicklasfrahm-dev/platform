package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/nicklasfrahm-dev/platform/pkg/selfupdate"
	"github.com/nicklasfrahm-dev/platform/pkg/version"
)

// binaryName is the name of the binary and the prefix of its release assets.
const binaryName = "up"

// versionCheckTimeout bounds the check for a newer release after every
// command, so that it never noticeably delays the command.
const versionCheckTimeout = time.Second

// newUpdater returns the client of the releases of up on GitHub.
func newUpdater() *selfupdate.Client {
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

// newUpgradeCommand returns the command that installs the latest stable
// release of up.
func newUpgradeCommand(updater *selfupdate.Client) *cobra.Command {
	return &cobra.Command{
		Use:   "upgrade",
		Short: "Install the latest stable release of up",
		Long:  "Install the latest stable release of up to ~/.local/bin/up.",
		Args:  cobra.NoArgs,
		// Checking for a newer release after an upgrade would compare the
		// release with the version of the replaced binary.
		PersistentPostRun: func(*cobra.Command, []string) {},
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			path, err := installPath()
			if err != nil {
				return err
			}

			return upgrade(ctx, cmd.ErrOrStderr(), updater, version.String(), path)
		},
	}
}

// upgrade installs the latest stable release of up to path, unless it is
// the current version, and reports the progress to out.
func upgrade(ctx context.Context, out io.Writer, updater *selfupdate.Client, current, path string) error {
	release, err := updater.Latest(ctx, assetName())
	if err != nil {
		return fmt.Errorf("failed to find the latest release: %w", err)
	}

	style := newStyler(out)

	if current == release.Tag {
		_, _ = fmt.Fprintln(out, style.success("up "+style.bold(current)+" is already the latest release"))

		return nil
	}

	_, _ = fmt.Fprintf(out, "Downloading up %s\n", style.bold(release.Tag))

	// The bar redraws its line, which only works on a terminal.
	var (
		bar      *selfupdate.ProgressBar
		progress io.Writer
	)

	if isTerminal(out) {
		bar = selfupdate.NewProgressBar(out, release.Asset.Size)
		progress = bar
	}

	err = updater.Install(ctx, release.Asset, path, progress)

	if bar != nil {
		bar.Finish()
	}

	if err != nil {
		return fmt.Errorf("failed to upgrade: %w", err)
	}

	_, _ = fmt.Fprintln(out, style.success("Installed up "+style.bold(release.Tag)+" to "+path))

	return nil
}

// checkVersion recommends `up upgrade` if a stable release newer than the
// current version is available. It runs after every command and does nothing
// if the latest release cannot be found within versionCheckTimeout.
func checkVersion(cmd *cobra.Command, updater *selfupdate.Client, current string) {
	ctx, cancel := context.WithTimeout(cmd.Context(), versionCheckTimeout)
	defer cancel()

	release, err := updater.Latest(ctx, assetName())
	if err != nil {
		return
	}

	if !selfupdate.Newer(current, release.Tag) {
		return
	}

	style := newStyler(cmd.ErrOrStderr())
	_, _ = fmt.Fprintf(cmd.ErrOrStderr(),
		"\nA new release of up is available: %s → %s\nRun %s to install it.\n",
		style.muted(current), style.bold(release.Tag), style.command("up upgrade"))
}
