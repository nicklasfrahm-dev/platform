package serve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"

	"github.com/nicklasfrahm-dev/platform/pkg/argocd"
	"github.com/nicklasfrahm-dev/platform/pkg/cache"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/vulnerability"
	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
	"github.com/nicklasfrahm-dev/platform/pkg/rollout"
	"github.com/nicklasfrahm-dev/platform/pkg/webhook"
)

// resyncInterval is how often a replica checks whether the sources that may
// change without an event expired. Each source is only read again once its
// own cache expired.
const resyncInterval = 15 * time.Second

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
//     commit, or cancels the tasks it supersedes, and brings all other pull
//     requests with auto-merge up to date with it.
//   - One replica brings a pull request up to date with the base branch as
//     soon as auto-merge was enabled on it.
//   - Every replica records a task as the event reports it when one changed,
//     even before the GitHub API lists the change, and reloads the tasks.
//   - Every replica renders the secrets again when one changed.
//   - Every replica renders the cached resources again when any replica
//     refreshed them.
//   - Every replica renders the cleanup policies again when any replica
//     changed or applied them.
//   - One replica forwards a push to the ArgoCD instances of the clusters it
//     affects, if argoCD is not nil.
//   - One replica rolls out the clusters a push changes, if rollouts is not
//     nil.
func subscribe(
	bus *eventbus.Postgres,
	configService *configuration.Service,
	domains caches,
	taskService *task.Service,
	secretService *secret.Service,
	argoCD *argocd.Notifier,
	rollouts *rollout.Handler,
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
		{Name: "warm-caches", Types: revisions, Delivery: eventbus.Exclusive, Handler: warmCaches(sync, domains.warmers())},
		{Name: "rebase-tasks", Types: revisions, Delivery: eventbus.Exclusive, Handler: rebaseTasks(sync, taskService)},
		{Name: "invalidate-tasks", Types: task.EventTypes, Delivery: eventbus.Broadcast, Handler: observeTasks(taskService)},
		{
			Name:     "invalidate-secrets",
			Types:    secret.EventTypes,
			Delivery: eventbus.Broadcast,
			Handler:  invalidate(secretService.Invalidate),
		},
		{
			Name:     "render-caches",
			Types:    cache.EventTypes,
			Delivery: eventbus.Broadcast,
			Handler: func(context.Context, event.Event) error {
				domains.refreshes.Publish(struct{}{})

				return nil
			},
		},
	}

	subscriptions = slices.Concat(subscriptions, pullRequestSubscriptions(taskService),
		artifactSubscriptions(domains.cachedArtifacts()), policySubscriptions(domains.policies),
		scanSubscriptions(domains.scans, domains.scanLoop), argoCDSubscriptions(argoCD),
		rolloutSubscriptions(rollouts))

	for _, sub := range subscriptions {
		err := bus.Subscribe(sub)
		if err != nil {
			return fmt.Errorf("failed to subscribe %s: %w", sub.Name, err)
		}
	}

	return nil
}

// pullRequestSubscriptions bring a pull request up to date with the base
// branch on one replica once auto-merge was enabled on it.
func pullRequestSubscriptions(taskService *task.Service) []eventbus.Subscription {
	return []eventbus.Subscription{{
		Name:     "update-pull-request",
		Types:    []string{task.EventAutoMergeEnabled},
		Delivery: eventbus.Exclusive,
		Handler:  updatePullRequest(taskService),
	}}
}

// scanSubscriptions show the scans that any replica saved on every replica
// and, if this replica may scan, scan as soon as the artifacts changed.
func scanSubscriptions(scans *vulnerability.Service, loop *vulnerability.Loop) []eventbus.Subscription {
	invalidateScans := eventbus.Subscription{
		Name:     "invalidate-scans",
		Types:    vulnerability.EventTypes,
		Delivery: eventbus.Broadcast,
		Handler:  invalidate(scans.Invalidate),
	}

	if loop == nil {
		return []eventbus.Subscription{invalidateScans}
	}

	// The loop only scans on the replica that leads, so every replica wakes
	// its own.
	return []eventbus.Subscription{invalidateScans, {
		Name:     "wake-scans",
		Types:    []string{cache.EventRefreshed},
		Delivery: eventbus.Broadcast,
		Handler: func(_ context.Context, evt event.Event) error {
			if evt.Subject() == cache.Artifacts.Name {
				loop.Wake()
			}

			return nil
		},
	}}
}

// invalidate handles events by invalidating what the web interface shows,
// so that it renders it again.
func invalidate(invalidate func()) eventbus.Handler {
	return func(context.Context, event.Event) error {
		invalidate()

		return nil
	}
}

// argoCDSubscriptions forward a push to the ArgoCD instances of the clusters
// it affects on one replica, unless argoCD is nil.
func argoCDSubscriptions(argoCD *argocd.Notifier) []eventbus.Subscription {
	if argoCD == nil {
		return nil
	}

	return []eventbus.Subscription{{
		Name:     "notify-argocd",
		Types:    []string{argocd.EventPushReceived},
		Delivery: eventbus.Exclusive,
		Handler:  argoCD.Handle,
	}}
}

// rolloutSubscriptions roll out the clusters a push changes on one replica,
// unless rollouts is nil.
func rolloutSubscriptions(rollouts *rollout.Handler) []eventbus.Subscription {
	if rollouts == nil {
		return nil
	}

	return []eventbus.Subscription{{
		Name:     "rollout-clusters",
		Types:    []string{argocd.EventPushReceived},
		Delivery: eventbus.Exclusive,
		Handler:  rollouts.Handle,
	}}
}

// policySubscriptions render the cleanup policies again on every replica when
// any replica changed or applied them.
func policySubscriptions(policies *registry.Policies) []eventbus.Subscription {
	return []eventbus.Subscription{{
		Name:     "render-cleanup-policies",
		Types:    registry.PolicyEventTypes,
		Delivery: eventbus.Broadcast,
		Handler: func(context.Context, event.Event) error {
			policies.Invalidate()

			return nil
		},
	}}
}

// artifactSubscriptions refresh the artifacts when a version was published or
// versions were cleaned up: one replica rebuilds them in the cache, which all
// replicas share, and every replica renders the pages showing them again once
// they were rebuilt.
// Publications that the cache was already refreshed after, such as the other
// packages of a release, are coalesced. Without artifacts, there are none.
func artifactSubscriptions(artifacts *registry.Cache) []eventbus.Subscription {
	if artifacts == nil {
		return nil
	}

	published := []string{registry.EventArtifactPublished, registry.EventCleanupCompleted}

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

// observeTasks returns a handler that records the task an event reports. An
// event that cannot be decoded still reloads the tasks.
func observeTasks(taskService *task.Service) eventbus.Handler {
	return func(ctx context.Context, evt event.Event) error {
		changed, err := task.FromEvent(evt)
		if err != nil {
			taskService.Invalidate()

			return fmt.Errorf("failed to observe task: %w", err)
		}

		err = taskService.Observe(ctx, changed)
		if err != nil {
			return fmt.Errorf("failed to record task: %w", err)
		}

		return nil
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

// updatePullRequest returns a handler that brings the pull request that
// auto-merge was enabled on up to date with the base branch.
func updatePullRequest(taskService *task.Service) eventbus.Handler {
	return func(ctx context.Context, evt event.Event) error {
		pull, err := task.PullRequestFromEvent(evt)
		if err != nil {
			return err //nolint:wrapcheck // The task package describes the event.
		}

		err = taskService.UpdatePullRequest(ctx, pull)
		if err != nil {
			return err //nolint:wrapcheck // The task service describes the pull request.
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
// replica loads, resyncs the sources that may change without an event and
// runs the bus. The returned function stops the bus and waits until it
// stopped.
func startBus(
	ctx context.Context,
	cfg *config,
	logger *slog.Logger,
	bus *eventbus.Postgres,
	configService *configuration.Service,
	domains caches,
	taskService *task.Service,
	secretService *secret.Service,
) (func(), error) {
	warmers := domains.warmers()
	argoCD := newArgoCDNotifier(cfg, configService, logger)
	rollouts := newRolloutHandler(cfg, configService, secretService, taskService, logger)

	err := subscribe(bus, configService, domains, taskService, secretService, argoCD, rollouts)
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

	go resync(ctx, logger, resyncInterval, configService, taskService, secretService, warmers)

	scansDone := runScans(ctx, domains.scanLoop)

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
		<-scansDone
	}, nil
}

// runScans runs the loop that scans images until ctx is done, unless loop
// is nil. The returned channel is closed once the loop returned.
func runScans(ctx context.Context, loop *vulnerability.Loop) <-chan struct{} {
	done := make(chan struct{})

	if loop == nil {
		close(done)

		return done
	}

	go func() {
		defer close(done)

		loop.Run(ctx)
	}()

	return done
}

// resync checks the sources that may change without an event whenever their
// cached state expired: the repository and the pull requests of tasks, which
// webhooks may not report, the secret provider, whose own interface changes
// secrets, too, and the upstream data of the cached resources.
// Their changes are announced on the event bus, which renders them in the
// web interface, so that its event streams never poll.
func resync(
	ctx context.Context,
	logger *slog.Logger,
	interval time.Duration,
	configService *configuration.Service,
	taskService *task.Service,
	secretService *secret.Service,
	warmers []warmer,
) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		// A stale snapshot is revalidated in the background, which
		// announces a new commit once it has been loaded.
		_, _ = configService.Snapshot(ctx)

		// Stale caches are refreshed in the background, which announces
		// the refresh.
		errs := []error{taskService.Sync(ctx), secretService.Sync(ctx)}
		for _, stale := range warmers {
			errs = append(errs, stale.Warm(ctx))
		}

		err := errors.Join(errs...)
		if err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "Failed to resync", slog.Any("error", err))
		}
	}
}

// registerEvents registers the event stream and the webhooks.
func registerEvents(
	mux *http.ServeMux,
	cfg *config,
	bus *eventbus.Postgres,
	logger *slog.Logger,
	publishPushes bool,
) error {
	eventbus.NewRouter(bus, logger, eventbus.DefaultHeartbeat).Register(mux)

	return registerWebhooks(mux, cfg, bus, logger, publishPushes)
}

// registerWebhooks receives the webhooks of the GitHub App if a secret is
// configured: pushes to the served branch announce new commits, closed pull
// requests of tasks complete, fail or cancel them, enabling auto-merge on a
// pull request brings it up to date and published packages refresh the
// artifacts. If publishPushes is set, pushes to the served
// branch are also published with their changed files, which are forwarded to
// the ArgoCD instances of the clusters and roll out the changed clusters.
func registerWebhooks(
	mux *http.ServeMux,
	cfg *config,
	publisher eventbus.Publisher,
	logger *slog.Logger,
	publishPushes bool,
) error {
	if cfg.GitHubWebhookSecret == nil {
		return nil
	}

	pullRequests, err := task.PullRequestConverter(cfg.GitURL)
	if err != nil {
		return fmt.Errorf("failed to configure webhooks: %w", err)
	}

	autoMerge, err := task.AutoMergeConverter(cfg.GitURL, cfg.GitBranch)
	if err != nil {
		return fmt.Errorf("failed to configure webhooks: %w", err)
	}

	receiver := webhook.NewGitHub(cfg.GitHubWebhookSecret, publisher, logger)
	receiver.Handle("push", configuration.PushConverter(cfg.GitURL, cfg.GitBranch))
	receiver.Handle("pull_request", pullRequests)
	receiver.Handle("pull_request", autoMerge)

	if publishPushes {
		receiver.Handle("push", argocd.PushConverter(cfg.GitURL, cfg.GitBranch))
	}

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
