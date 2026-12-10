package serve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/cloudevents/sdk-go/v2/event"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
	"github.com/nicklasfrahm-dev/platform/pkg/webhook"
)

// openBus connects to the database that carries the events between the
// replicas and migrates it. up does not start without it.
func openBus(ctx context.Context, cfg *config, logger *slog.Logger) (*eventbus.Postgres, error) {
	ctx, cancel := context.WithTimeout(ctx, databaseTimeout)
	defer cancel()

	bus, err := eventbus.OpenPostgres(ctx, cfg.DatabaseURL, eventbus.Options{Logger: logger})
	if err != nil {
		return nil, fmt.Errorf("failed to open event bus: %w", err)
	}

	return bus, nil
}

// subscribe registers the handlers that keep the replicas in sync with the
// repository and its pull requests:
//
//   - Every replica serves a new commit as soon as it is announced, instead
//     of noticing it with its next poll.
//   - One replica fills the caches from the new commit, so that the first
//     request does not have to wait for them.
//   - One replica rebases the pull requests of running tasks onto the new
//     commit, or cancels the tasks it supersedes.
//   - Every replica reloads the tasks when one changed.
//   - Every replica renders the secrets again when one changed.
func subscribe(
	bus *eventbus.Postgres,
	configService *configuration.Service,
	warmers []warmer,
	taskService *task.Service,
	secretService *secret.Service,
	artifacts *registry.Cache,
) error {
	revisions := []string{configuration.EventRevisionUpdated}
	sync := syncRevision(configService)

	subscriptions := []eventbus.Subscription{
		{
			Name:     "sync-configuration",
			Types:    revisions,
			Delivery: eventbus.Broadcast,
			Handler: func(ctx context.Context, evt event.Event) error {
				// A new commit may be the merge of a task's pull request.
				defer taskService.Invalidate()

				return sync(ctx, evt)
			},
		},
		{Name: "warm-caches", Types: revisions, Delivery: eventbus.Exclusive, Handler: warmCaches(sync, warmers)},
		{Name: "rebase-tasks", Types: revisions, Delivery: eventbus.Exclusive, Handler: rebaseTasks(sync, taskService)},
		{
			Name:     "invalidate-tasks",
			Types:    task.EventTypes,
			Delivery: eventbus.Broadcast,
			Handler: func(context.Context, event.Event) error {
				taskService.Invalidate()

				return nil
			},
		},
		{
			Name:     "invalidate-secrets",
			Types:    secret.EventTypes,
			Delivery: eventbus.Broadcast,
			Handler: func(context.Context, event.Event) error {
				secretService.Invalidate()

				return nil
			},
		},
	}

	if artifacts != nil {
		subscriptions = append(subscriptions, artifactSubscriptions(artifacts)...)
	}

	for _, sub := range subscriptions {
		err := bus.Subscribe(sub)
		if err != nil {
			return fmt.Errorf("failed to subscribe %s: %w", sub.Name, err)
		}
	}

	return nil
}

// artifactSubscriptions refresh the artifacts when a version was published:
// one replica rebuilds them in the cache, which all replicas share, and every
// replica renders the pages showing them again once they were rebuilt.
// Publications that the cache was already refreshed after, such as the other
// packages of a release, are coalesced.
func artifactSubscriptions(artifacts *registry.Cache) []eventbus.Subscription {
	published := []string{registry.EventArtifactPublished}

	return []eventbus.Subscription{
		{
			Name:     "refresh-artifacts",
			Types:    published,
			Delivery: eventbus.Exclusive,
			Handler: func(ctx context.Context, evt event.Event) error {
				_, err := artifacts.Refresh(ctx, evt.Time())
				if err != nil {
					return fmt.Errorf("failed to refresh artifacts: %w", err)
				}

				return nil
			},
		},
		{
			Name:     "render-artifacts",
			Types:    published,
			Delivery: eventbus.Broadcast,
			Handler: func(ctx context.Context, evt event.Event) error {
				err := artifacts.AwaitRefresh(ctx, evt.Time())
				if err != nil {
					return fmt.Errorf("failed to render artifacts: %w", err)
				}

				return nil
			},
		},
	}
}

// syncRevision returns a handler that serves the revision announced by an
// event.
func syncRevision(configService *configuration.Service) eventbus.Handler {
	return func(ctx context.Context, evt event.Event) error {
		revision, err := configuration.RevisionFromEvent(evt)
		if err != nil {
			return fmt.Errorf("failed to read revision: %w", err)
		}

		_, err = configService.Sync(ctx, revision)
		if err != nil {
			return fmt.Errorf("failed to sync revision %s: %w", revision.Commit, err)
		}

		return nil
	}
}

// warmCaches returns a handler that fills the caches once the announced
// revision is served.
func warmCaches(sync eventbus.Handler, warmers []warmer) eventbus.Handler {
	return func(ctx context.Context, evt event.Event) error {
		err := sync(ctx, evt)
		if err != nil {
			return err
		}

		errs := make([]error, 0, len(warmers))
		for _, cache := range warmers {
			errs = append(errs, cache.Warm(ctx))
		}

		return errors.Join(errs...)
	}
}

// rebaseTasks returns a handler that rebases the running tasks once the
// announced revision is served.
func rebaseTasks(sync eventbus.Handler, taskService *task.Service) eventbus.Handler {
	return func(ctx context.Context, evt event.Event) error {
		err := sync(ctx, evt)
		if err != nil {
			return err
		}

		err = taskService.Rebase(ctx)
		if err != nil {
			return fmt.Errorf("failed to rebase tasks: %w", err)
		}

		return nil
	}
}

// announceRevisions publishes every commit this replica loads, so that the
// other replicas serve it, too, and the tasks are rebased even without a
// webhook. The webhook and all replicas announce a commit with the same
// event, which is only delivered once.
func announceRevisions(
	ctx context.Context,
	logger *slog.Logger,
	revisions <-chan configuration.Revision,
	publisher eventbus.Publisher,
) {
	for {
		select {
		case <-ctx.Done():
			return
		case revision := <-revisions:
			evt, err := configuration.RevisionEvent(revision)
			if err == nil {
				err = publisher.Publish(ctx, evt)
			}

			if err != nil {
				logger.WarnContext(ctx, "Failed to announce revision",
					slog.String("commit", revision.Commit),
					slog.Any("error", err),
				)
			}
		}
	}
}

// startBus subscribes the handlers of the events, announces the commits this
// replica loads and runs the bus. The returned function stops the bus and
// waits until it stopped.
func startBus(
	ctx context.Context,
	logger *slog.Logger,
	bus *eventbus.Postgres,
	configService *configuration.Service,
	warmers []warmer,
	taskService *task.Service,
	secretService *secret.Service,
	artifacts *registry.Cache,
) (func(), error) {
	err := subscribe(bus, configService, warmers, taskService, secretService, artifacts)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	revisions, unsubscribe := configService.Subscribe()

	go func() {
		defer unsubscribe()

		announceRevisions(ctx, logger, revisions, bus)
	}()

	go func() {
		defer close(done)

		err := bus.Run(ctx)
		if err != nil {
			logger.ErrorContext(ctx, "Failed to run event bus", slog.Any("error", err))
		}
	}()

	return func() {
		cancel()
		<-done
	}, nil
}

// registerEvents registers the event stream and the webhooks.
func registerEvents(mux *http.ServeMux, cfg *config, bus *eventbus.Postgres, logger *slog.Logger) error {
	eventbus.NewRouter(bus, logger, eventbus.DefaultHeartbeat).Register(mux)

	return registerWebhooks(mux, cfg, bus, logger)
}

// registerWebhooks receives the webhooks of the GitHub App if a secret is
// configured: pushes to the served branch announce new commits, closed pull
// requests of tasks complete, fail or cancel them and published packages
// refresh the artifacts.
func registerWebhooks(mux *http.ServeMux, cfg *config, publisher eventbus.Publisher, logger *slog.Logger) error {
	if cfg.GitHubWebhookSecret == nil {
		return nil
	}

	pullRequests, err := task.PullRequestConverter(cfg.GitURL)
	if err != nil {
		return fmt.Errorf("failed to configure webhooks: %w", err)
	}

	receiver := webhook.NewGitHub(cfg.GitHubWebhookSecret, publisher, logger)
	receiver.Handle("push", configuration.PushConverter(cfg.GitURL, cfg.GitBranch))
	receiver.Handle("pull_request", pullRequests)

	// The registry is only read as the GitHub App.
	if cfg.GitHubApp != nil {
		packages, err := registry.PackageConverter(cfg.GitURL)
		if err != nil {
			return fmt.Errorf("failed to configure webhooks: %w", err)
		}

		// Package events come from a webhook of the repository, as GitHub
		// Apps cannot subscribe to them. Both events of a push yield the
		// same event, so that either may be subscribed.
		receiver.Handle("registry_package", packages)
		receiver.Handle("package", packages)
	}

	receiver.Register(mux)

	return nil
}
