package serve

import (
	"log/slog"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/rollout"
)

// rolloutEnabled reports whether the clusters that the pushes of the GitHub
// App change are rolled out, which requires that up receives webhooks.
func rolloutEnabled(cfg *config) bool {
	return cfg.TalosRollout && cfg.GitHubWebhookSecret != nil
}

// newRolloutHandler creates the handler that queues the TalosRollout tasks
// of the clusters that the pushes of the GitHub App change, or nil if that is
// not enabled. Without a secret
// provider, the rollout is disabled, as the control plane must stay
// available without it.
func newRolloutHandler(
	cfg *config,
	configService *configuration.Service,
	secretService *secret.Service,
	taskService *task.Service,
	logger *slog.Logger,
) *rollout.Handler {
	if !rolloutEnabled(cfg) {
		return nil
	}

	if !secretService.Enabled() {
		logger.Error("Rollout of clusters requires a secret provider, the rollout is disabled")

		return nil
	}

	return rollout.NewHandler(rollout.Options{
		Source:  configService,
		Bundles: secretService,
		Tasks:   taskService,
		Logger:  logger,
	})
}

// rolloutExecutors returns the executor of TalosRollout tasks, which roll
// out clusters, if the rollout of clusters is enabled. It requires a secret
// provider.
func rolloutExecutors(
	cfg *config,
	configService *configuration.Service,
	secretService *secret.Service,
	logger *slog.Logger,
) task.Executors {
	if !rolloutEnabled(cfg) || !secretService.Enabled() {
		return task.Executors{}
	}

	return task.Executors{
		task.TalosRollout: rollout.NewRollouts(rollout.Options{
			Source:  configService,
			Bundles: secretService,
			Logger:  logger,
		}),
	}
}
