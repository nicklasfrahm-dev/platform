package talos

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
)

var (
	// ErrRolloutStopped is returned if a rollout stopped at a node that
	// failed, so that the nodes after it were left alone.
	ErrRolloutStopped = errors.New("rollout stopped")

	errNoSecretBundle = errors.New("no secret bundle")
	errInvalidCluster = errors.New("invalid cluster name")
)

// Rollout generates the configs of a cluster with its secret bundle and
// applies them to its nodes, one after another. Each node must be ready
// again before the next one is touched, and the rollout stops at the first
// node that fails, so that at most one node is disrupted at a time. The
// secret bundle, the configs and the talosconfig are only kept in memory,
// so that none of them outlive the rollout. Unlike `up talos gen`, a rollout
// never generates a secret bundle, as the nodes only accept configs of the
// bundle they were installed with.
type Rollout struct {
	// Dial returns the dialer of the nodes of a cluster with its
	// talosconfig. It defaults to a ClientDialer.
	Dial func(talosconfig *clientconfig.Config) Dialer
	// PollInterval is how often a node is checked until it is ready, or the
	// default of Applier if zero.
	PollInterval time.Duration
	// ReadyTimeout bounds how long a node may take to be ready again, or
	// ReadyTimeout of the package if zero.
	ReadyTimeout time.Duration
	// Hooks report the progress of the rollout.
	Hooks RolloutHooks
}

// RolloutHooks report the progress of a rollout. Hooks that are nil are
// skipped.
type RolloutHooks struct {
	// Generated is called once the configs of all pools were generated.
	Generated func(cls *Cluster)
	// Applying is called before the config is applied to a node.
	Applying func(pool cluster.MetaPool, node cluster.MetaNode)
	// Waiting is called once the config was applied to a node, before
	// waiting until it is ready.
	Waiting func(pool cluster.MetaPool, node cluster.MetaNode)
	// Applied is called with the outcome of every node.
	Applied func(result NodeResult)
}

// NodeResult is the outcome of the rollout of a node.
type NodeResult struct {
	Pool cluster.MetaPool
	Node cluster.MetaNode
	// Maintenance reports that the config was applied in maintenance mode.
	Maintenance bool
	// Err is why the config could not be applied or the node is not ready,
	// or nil.
	Err error
}

// Run rolls out the cluster called name, whose directory src contains its
// meta.yaml and patches/, with secretBundle. Generating the configs fails
// before any node is touched. Otherwise, the config is applied to one node
// after another, each of which must be ready before the next. The outcome of
// every node that was touched is returned, with an error wrapping
// ErrRolloutStopped if one failed.
func (r *Rollout) Run(ctx context.Context, name string, src fs.FS, secretBundle []byte) ([]NodeResult, error) {
	cls, configs, err := generateRollout(name, src, secretBundle)
	if err != nil {
		return nil, err
	}

	if r.Hooks.Generated != nil {
		r.Hooks.Generated(cls)
	}

	dial := r.Dial
	if dial == nil {
		dial = func(talosconfig *clientconfig.Config) Dialer { return ClientDialer{Config: talosconfig} }
	}

	applier := &Applier{Dialer: dial(configs.Talosconfig), PollInterval: r.PollInterval}

	return r.apply(ctx, cls, configs, applier)
}

// generateRollout loads the cluster called name from src and generates its
// configs with secretBundle.
func generateRollout(name string, src fs.FS, secretBundle []byte) (*Cluster, *Configs, error) {
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name {
		return nil, nil, fmt.Errorf("%w %q", errInvalidCluster, name)
	}

	if len(bytes.TrimSpace(secretBundle)) == 0 {
		return nil, nil, fmt.Errorf("%w for cluster %q", errNoSecretBundle, name)
	}

	cls, err := LoadFS(src, name)
	if err != nil {
		return nil, nil, err
	}

	parsed, err := ParseSecretBundle(secretBundle)
	if err != nil {
		return nil, nil, err
	}

	configs, err := Generate(cls, parsed)
	if err != nil {
		return nil, nil, err
	}

	return cls, configs, nil
}

// apply applies configs to the nodes of cls, one after another, and stops
// at the first node that fails or is not ready again.
func (r *Rollout) apply(ctx context.Context, cls *Cluster, configs *Configs, applier *Applier) ([]NodeResult, error) {
	results := make([]NodeResult, 0, cls.Nodes())

	for _, pool := range cls.Meta.Pools {
		for _, node := range pool.Nodes {
			if r.Hooks.Applying != nil {
				r.Hooks.Applying(pool, node)
			}

			result := r.applyNode(ctx, applier, pool, node, NodeConfig(configs.Pools[pool.Name], cls.Hostname(node)))
			results = append(results, result)

			if r.Hooks.Applied != nil {
				r.Hooks.Applied(result)
			}

			if result.Err != nil {
				return results, fmt.Errorf("%w at %s, %d of %d nodes were left alone: %w",
					ErrRolloutStopped, nodeLabel(node), cls.Nodes()-len(results), cls.Nodes(), result.Err)
			}
		}
	}

	return results, nil
}

// applyNode applies config to node and waits until it is ready again.
func (r *Rollout) applyNode(
	ctx context.Context,
	applier *Applier,
	pool cluster.MetaPool,
	node cluster.MetaNode,
	config []byte,
) NodeResult {
	result := NodeResult{Pool: pool, Node: node}

	result.Maintenance, result.Err = applier.Apply(ctx, node.Host, config)
	if result.Err != nil {
		return result
	}

	if r.Hooks.Waiting != nil {
		r.Hooks.Waiting(pool, node)
	}

	ctx, cancel := context.WithTimeout(ctx, cmp.Or(r.ReadyTimeout, ReadyTimeout))
	defer cancel()

	result.Err = applier.WaitReady(ctx, node.Host)

	return result
}

// nodeLabel names node by its name, or by its host if it has none.
func nodeLabel(node cluster.MetaNode) string {
	if node.Name == "" {
		return node.Host
	}

	return node.Name
}
