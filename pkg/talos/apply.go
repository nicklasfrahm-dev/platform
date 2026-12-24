package talos

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/api/common"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gopkg.in/yaml.v3"
)

const (
	// ApplyTimeout bounds the application of a config to a node.
	ApplyTimeout = time.Minute
	// UpgradeTimeout bounds the request to upgrade a node, which Talos only
	// answers once it pulled and validated the installer image. Slow nodes
	// take minutes for that, and a request that times out leaves the
	// validation running, which fails every retry until it finished.
	UpgradeTimeout = 10 * time.Minute
	// ReadyTimeout bounds how long a node may take to be ready again.
	ReadyTimeout = 30 * time.Minute
	// DefaultPollInterval is how often a node is checked until it is ready.
	DefaultPollInterval = 5 * time.Second
)

var (
	// ErrTalosTimeout is returned if Talos does not come up in time.
	ErrTalosTimeout = errors.New("timed out waiting for Talos")
	// ErrNotReady is returned if Talos does not report a node as ready in
	// time.
	ErrNotReady = errors.New("node is not ready")
	// ErrUnreachable is returned if a config could not be applied to a node,
	// as neither its Talos API nor its maintenance mode could be reached.
	ErrUnreachable = errors.New("node is unreachable")

	errStage = errors.New("stage is")
	errRuns  = errors.New("runs Talos")
)

// stageRunning is the stage of a node that booted and runs its services.
const stageRunning = "running"

// Applier applies configs to the nodes of a cluster through their Talos API.
type Applier struct {
	Dialer Dialer
	// PollInterval is how often a node is checked until it is ready. It
	// defaults to DefaultPollInterval.
	PollInterval time.Duration
}

// Apply applies config to the node at host. If the node rejects it, it is
// applied in maintenance mode, which is how new nodes are installed. It
// reports whether the config was applied in maintenance mode.
func (a *Applier) Apply(ctx context.Context, host string, config []byte) (bool, error) {
	apply := func(ctx context.Context, node Node) error { return node.ApplyConfiguration(ctx, config) }

	err := a.call(ctx, ApplyTimeout, a.Dialer.Dial, host, apply)
	if err == nil {
		return false, nil
	}

	maintenanceErr := a.call(ctx, ApplyTimeout, a.Dialer.DialMaintenance, host, apply)
	if maintenanceErr == nil {
		return true, nil
	}

	if unreachable(err) && unreachable(maintenanceErr) {
		return false, fmt.Errorf("%w: %w, also in maintenance mode: %w", ErrUnreachable, err, maintenanceErr)
	}

	return false, fmt.Errorf("%w, also in maintenance mode: %w", err, maintenanceErr)
}

// unreachable reports whether err is from a node that could not be reached,
// such as without a route to it, unlike from a node that rejected a request.
func unreachable(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}

	code := status.Code(err)

	return code == codes.Unavailable || code == codes.DeadlineExceeded
}

// Reboot reboots the node at host.
func (a *Applier) Reboot(ctx context.Context, host string) error {
	return a.call(ctx, ApplyTimeout, a.Dialer.Dial, host, func(ctx context.Context, node Node) error {
		return node.Reboot(ctx)
	})
}

// Upgrade tells the node at host to upgrade to the Talos of the installer
// image, which it does after the request returned.
func (a *Applier) Upgrade(ctx context.Context, host, image string) error {
	return a.call(ctx, UpgradeTimeout, a.Dialer.Dial, host, func(ctx context.Context, node Node) error {
		return node.Upgrade(ctx, image)
	})
}

// Version returns the version of Talos that the node at host runs.
func (a *Applier) Version(ctx context.Context, host string) (string, error) {
	var version string

	err := a.call(ctx, ApplyTimeout, a.Dialer.Dial, host, func(ctx context.Context, node Node) error {
		var err error

		version, err = node.Version(ctx)

		return err //nolint:wrapcheck // The node describes its errors.
	})

	return version, err
}

// Schematic returns the schematic of the image factory that the image of
// the node at host was built from, or empty if it was not built by one.
func (a *Applier) Schematic(ctx context.Context, host string) (string, error) {
	var schematic string

	err := a.call(ctx, ApplyTimeout, a.Dialer.Dial, host, func(ctx context.Context, node Node) error {
		var err error

		schematic, err = node.Schematic(ctx)

		return err //nolint:wrapcheck // The node describes its errors.
	})

	return schematic, err
}

// KubernetesVersion returns the version of Kubernetes that the kubelet of the
// node at host runs, the tag of its image such as v1.34.2.
func (a *Applier) KubernetesVersion(ctx context.Context, host string) (string, error) {
	images, err := a.KubernetesImages(ctx, host)
	if err != nil {
		return "", err
	}

	return imageTag(images.Kubelet)
}

// KubernetesImages returns the images of the components of Kubernetes that
// the node at host runs.
func (a *Applier) KubernetesImages(ctx context.Context, host string) (KubernetesImages, error) {
	var images KubernetesImages

	err := a.call(ctx, ApplyTimeout, a.Dialer.Dial, host, func(ctx context.Context, node Node) error {
		var err error

		images, err = node.KubernetesImages(ctx)

		return err //nolint:wrapcheck // The node describes its errors.
	})

	return images, err
}

// PullImage pulls image for namespace of containerd on the node at host,
// which may take as long as the pull of an installer image.
func (a *Applier) PullImage(
	ctx context.Context, host string, namespace common.ContainerdNamespace, image string,
) error {
	return a.call(ctx, UpgradeTimeout, a.Dialer.Dial, host, func(ctx context.Context, node Node) error {
		return node.PullImage(ctx, namespace, image)
	})
}

// Kubeconfig returns the admin kubeconfig of the cluster from the node of
// its control plane at host.
func (a *Applier) Kubeconfig(ctx context.Context, host string) ([]byte, error) {
	var kubeconfig []byte

	err := a.call(ctx, ApplyTimeout, a.Dialer.Dial, host, func(ctx context.Context, node Node) error {
		var err error

		kubeconfig, err = node.Kubeconfig(ctx)

		return err //nolint:wrapcheck // The node describes its errors.
	})

	return kubeconfig, err
}

// Ready returns nil if Talos reports the node at host as running and ready,
// or why it is not.
func (a *Applier) Ready(ctx context.Context, host string) error {
	return a.call(ctx, ApplyTimeout, a.Dialer.Dial, host, ready)
}

// WaitTalos waits until the Talos API of the node at host responds or ctx is
// done.
func (a *Applier) WaitTalos(ctx context.Context, host string) error {
	interval := a.pollInterval()

	err := poll(ctx, interval, func(ctx context.Context) error {
		return a.call(ctx, interval, a.Dialer.Dial, host, func(ctx context.Context, node Node) error {
			_, err := node.Version(ctx)

			return err //nolint:wrapcheck // The node describes its errors.
		})
	})
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w on %s", ErrTalosTimeout, host)
	}

	return err
}

// WaitReady waits until Talos reports the node at host as running and
// ready, which means that its services are healthy, or until ctx is done. It
// waits one poll interval first, as the services that a config change
// affects are restarted after the config was applied.
func (a *Applier) WaitReady(ctx context.Context, host string) error {
	interval := a.pollInterval()
	timer := time.NewTimer(interval)

	select {
	case <-ctx.Done():
		timer.Stop()

		return fmt.Errorf("%w: %s: %w", ErrNotReady, host, ctx.Err())
	case <-timer.C:
	}

	return a.waitFor(ctx, host, ready)
}

// WaitInstalled waits until the node at host runs version of Talos from the
// schematic of the installer image, if it has one, and Talos reports it as
// running and ready, or until ctx is done. It is how an upgraded node is
// awaited, which runs the previous version and schematic until it rebooted.
func (a *Applier) WaitInstalled(ctx context.Context, host, version, image string) error {
	want := InstallerSchematic(image)

	return a.waitFor(ctx, host, func(ctx context.Context, node Node) error {
		running, err := node.Version(ctx)
		if err != nil {
			return err //nolint:wrapcheck // The node describes its errors.
		}

		if !SameVersion(running, version) {
			return fmt.Errorf("%w %s, want %s", errRuns, running, version)
		}

		if want != "" {
			schematic, err := node.Schematic(ctx)
			if err != nil {
				return err //nolint:wrapcheck // The node describes its errors.
			}

			if schematic != want {
				return fmt.Errorf("%w schematic %q, want %q", errRuns, schematic, want)
			}
		}

		return ready(ctx, node)
	})
}

// waitFor checks the node at host every poll interval until check returns
// nil or ctx is done, in which case the last error of check is returned.
func (a *Applier) waitFor(ctx context.Context, host string, check func(context.Context, Node) error) error {
	interval := a.pollInterval()

	var last error

	err := poll(ctx, interval, func(ctx context.Context) error {
		last = a.call(ctx, interval, a.Dialer.Dial, host, check)

		return last
	})
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrNotReady, host, cmp.Or(last, err))
	}

	return nil
}

// ready returns nil if node reports itself as running and ready, or why it
// is not.
func ready(ctx context.Context, node Node) error {
	status, err := node.MachineStatus(ctx)
	if err != nil {
		return err //nolint:wrapcheck // The node describes its errors.
	}

	return readiness(status)
}

// readiness returns nil if status reports a node as running and ready, or
// why it is not.
func readiness(status MachineStatus) error {
	if status.Stage == stageRunning && status.Ready {
		return nil
	}

	stage := cmp.Or(status.Stage, "unknown")
	if len(status.UnmetConditions) == 0 {
		return fmt.Errorf("%w %s", errStage, stage)
	}

	return fmt.Errorf("%w %s, unmet: %s", errStage, stage, strings.Join(status.UnmetConditions, ", "))
}

func (a *Applier) pollInterval() time.Duration {
	if a.PollInterval <= 0 {
		return DefaultPollInterval
	}

	return a.PollInterval
}

// call connects to the node at host with dial and sends it request for at
// most timeout.
func (a *Applier) call(
	ctx context.Context,
	timeout time.Duration,
	dial func(context.Context, string) (Node, error),
	host string,
	request func(context.Context, Node) error,
) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	node, err := dial(ctx, host)
	if err != nil {
		return err
	}

	defer func() { _ = node.Close() }()

	return request(ctx, node)
}

// poll calls attempt every interval until it succeeds or ctx is done, in
// which case the error of ctx is returned.
func poll(ctx context.Context, interval time.Duration, attempt func(context.Context) error) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		if attempt(ctx) == nil {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("stopped waiting: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

// NodeConfig returns the config of a pool for a node: the HostnameConfig of
// the pool is replaced with one that sets hostname, unless it is empty.
func NodeConfig(poolConfig []byte, hostname string) []byte {
	var buf bytes.Buffer

	buf.Write(withoutKind(poolConfig, "HostnameConfig"))

	if hostname != "" {
		_, _ = fmt.Fprintf(&buf, "\n---\napiVersion: v1alpha1\nkind: HostnameConfig\nhostname: %s\n", hostname)
	}

	return buf.Bytes()
}

var documentSeparator = regexp.MustCompile(`(?m)^---\s*$`)

// withoutKind returns the YAML documents in data, except the ones of kind.
func withoutKind(data []byte, kind string) []byte {
	var kept []string

	for _, document := range documentSeparator.Split(string(data), -1) {
		trimmed := strings.TrimSpace(document)
		if trimmed == "" || kindOf(trimmed) == kind {
			continue
		}

		kept = append(kept, trimmed)
	}

	if len(kept) == 0 {
		return nil
	}

	return []byte(strings.Join(kept, "\n---\n") + "\n")
}

func kindOf(document string) string {
	var header struct {
		Kind string `yaml:"kind"`
	}

	_ = yaml.Unmarshal([]byte(document), &header)

	return header.Kind
}
