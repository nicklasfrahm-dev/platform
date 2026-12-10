package talos

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	// ApplyTimeout bounds the application of a config to a node.
	ApplyTimeout = time.Minute
	// ReadyTimeout bounds how long a rebooted node may take to be ready.
	ReadyTimeout = 30 * time.Minute
	// DefaultPollInterval is how often a rebooted node is checked.
	DefaultPollInterval = 5 * time.Second
	// killDelay is how long kubectl may take to give up on its own before
	// it is killed.
	killDelay = time.Second
)

var (
	// ErrTalosTimeout is returned if Talos does not come up in time.
	ErrTalosTimeout = errors.New("timed out waiting for Talos")
	// ErrKubernetesTimeout is returned if a node is not ready in time.
	ErrKubernetesTimeout = errors.New("timed out waiting for the Kubernetes node")
)

// Applier applies configs to the nodes of a cluster with talosctl.
type Applier struct {
	Runner Runner
	// Talosconfig is the path of the talosconfig of the cluster.
	Talosconfig string
	// PollInterval is how often a rebooted node is checked. It defaults to
	// DefaultPollInterval.
	PollInterval time.Duration
}

// Apply applies config to the node at host. If the node rejects it, it is
// applied in maintenance mode, which is how new nodes are installed. It
// reports whether the config was applied in maintenance mode.
func (a *Applier) Apply(ctx context.Context, host string, config []byte) (bool, error) {
	file, err := os.CreateTemp("", "up-talos-*.yaml")
	if err != nil {
		return false, fmt.Errorf("failed to create temporary file: %w", err)
	}

	defer func() { _ = os.Remove(file.Name()) }()

	_, err = file.Write(config)

	err = errors.Join(err, file.Close())
	if err != nil {
		return false, fmt.Errorf("failed to write config: %w", err)
	}

	args := append(a.nodeArgs(host), "apply", "--file", file.Name())

	err = a.run(ctx, ApplyTimeout, args...)
	if err == nil {
		return false, nil
	}

	insecureErr := a.run(ctx, ApplyTimeout, append(args, "--insecure")...)
	if insecureErr != nil {
		return false, fmt.Errorf("failed to apply config, also in maintenance mode: %w", err)
	}

	return true, nil
}

// Reboot reboots the node at host.
func (a *Applier) Reboot(ctx context.Context, host string) error {
	err := a.Runner.Run(ctx, "talosctl", append(a.nodeArgs(host), "reboot")...)
	if err != nil {
		return fmt.Errorf("failed to reboot: %w", err)
	}

	return nil
}

// WaitTalos waits until the Talos API of the node at host responds or ctx is
// done.
func (a *Applier) WaitTalos(ctx context.Context, host string) error {
	interval := a.pollInterval()

	err := poll(ctx, interval, func(ctx context.Context) error {
		return a.run(ctx, interval, append(a.nodeArgs(host), "version")...)
	})
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w on %s", ErrTalosTimeout, host)
	}

	return err
}

// WaitKubernetes waits until the Kubernetes node called name is ready or ctx
// is done. It uses the current context of kubectl.
func (a *Applier) WaitKubernetes(ctx context.Context, name string) error {
	interval := a.pollInterval()

	err := poll(ctx, interval, func(ctx context.Context) error {
		// kubectl gives up on its own, but is killed if it does not.
		ctx, cancel := context.WithTimeout(ctx, interval+killDelay)
		defer cancel()

		return a.Runner.Run(ctx, "kubectl", "wait", "node", name, "--for=condition=Ready",
			fmt.Sprintf("--timeout=%ds", int(interval.Seconds())))
	})
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w %s", ErrKubernetesTimeout, name)
	}

	return err
}

func (a *Applier) nodeArgs(host string) []string {
	return []string{"--talosconfig", a.Talosconfig, "--endpoints", host, "--nodes", host}
}

func (a *Applier) pollInterval() time.Duration {
	if a.PollInterval <= 0 {
		return DefaultPollInterval
	}

	return a.PollInterval
}

// run runs talosctl with args for at most timeout.
func (a *Applier) run(ctx context.Context, timeout time.Duration, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	//nolint:wrapcheck // The callers add the context.
	return a.Runner.Run(ctx, "talosctl", args...)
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
