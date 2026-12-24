// Package serve provides `up serve`, which runs the control plane: the API,
// the web interface, the event bus and the webhooks.
package serve

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/mod/semver"

	"github.com/nicklasfrahm-dev/platform/cmd/up/upgrade"
	"github.com/nicklasfrahm-dev/platform/pkg/auth"
	"github.com/nicklasfrahm-dev/platform/pkg/cache"
	"github.com/nicklasfrahm-dev/platform/pkg/discovery"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/chart"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/identity"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/machine"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret/infisical"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/talosrelease"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/vulnerability"
	"github.com/nicklasfrahm-dev/platform/pkg/endoflife"
	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
	"github.com/nicklasfrahm-dev/platform/pkg/gomodule"
	"github.com/nicklasfrahm-dev/platform/pkg/helmrepo"
	"github.com/nicklasfrahm-dev/platform/pkg/pubsub"
	"github.com/nicklasfrahm-dev/platform/pkg/releases"
	"github.com/nicklasfrahm-dev/platform/pkg/selfupdate"
	"github.com/nicklasfrahm-dev/platform/pkg/telemetry"
	"github.com/nicklasfrahm-dev/platform/pkg/ui"
	"github.com/nicklasfrahm-dev/platform/pkg/version"
	"github.com/nicklasfrahm-dev/platform/pkg/webhook"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

// defaultWorkflowAppVersion is the application version of the workflows of
// a build whose version is not a semantic version, such as dev.
const defaultWorkflowAppVersion = "0"

// workflowAppVersion returns the application version of up's workflows for
// the version of up: its major version, such as 0 for v0.176.1 or 0.176.1,
// or defaultWorkflowAppVersion if it is not a semantic version. Replicas only
// resume the workflows of their own application version, so it only
// changes with major releases. Within one, workflows change their steps with
// patches or new versions of themselves, which resume the workflows in
// flight, see pkg/workflow.
func workflowAppVersion(version string) string {
	// The semver package only accepts versions with the prefix v.
	version = "v" + strings.TrimPrefix(version, "v")
	if !semver.IsValid(version) {
		return defaultWorkflowAppVersion
	}

	return strings.TrimPrefix(semver.Major(version), "v")
}

// workflowApp is the name of up as the application of its workflows.
const workflowApp = "up-server"

// RootCommand returns the command that runs the control plane.
func RootCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Serve the API and the web interface",
		Long: "Serve the API and the web interface of the control plane. " +
			"The server is configured with UP_* environment variables.",
		Args: cobra.NoArgs,
		// The server is upgraded by rolling out a new image, so there is
		// nobody to recommend `up upgrade` to.
		Annotations: map[string]string{upgrade.SkipVersionCheck: "true"},
		RunE: func(_ *cobra.Command, _ []string) error {
			return runServer()
		},
	}
}

// runServer runs the control plane until it receives SIGINT or SIGTERM.
func runServer() error {
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		return err
	}

	logger := newLogger(os.Stdout, cfg.LogLevel)
	slog.SetDefault(logger)

	ctx, stop := signalContext(logger)
	defer stop()

	// Tracing is enabled by the OTEL_* variables, such as those of the
	// service chart.
	shutdownTracing, err := telemetry.Setup(ctx, os.Getenv, logger, "up", version.String())
	if err != nil {
		return fmt.Errorf("failed to configure tracing: %w", err)
	}
	// Runs once the control plane has stopped, so that the spans of the
	// requests drained on shutdown are flushed, too.
	defer flushTraces(ctx, logger, shutdownTracing)

	// The workflows stop the control plane if they lost their lease and
	// could not be stopped in time, which fails it, so that the process
	// restarts instead of running workflows that others took over. Workflows
	// that stopped are launched again once the lease was renewed.
	ctx, fence := context.WithCancelCause(ctx)
	defer fence(nil)

	return withFence(ctx, runControlPlane(ctx, cfg, logger, fence))
}

// runControlPlane connects the control plane to its dependencies and serves
// it until ctx is cancelled. fence cancels ctx once the workflows lost their
// lease.
func runControlPlane(ctx context.Context, cfg *config, logger *slog.Logger, fence context.CancelCauseFunc) error {
	configService, app, err := newConfigService(cfg, logger)
	if err != nil {
		return err
	}

	stores, err := openStores(ctx, cfg)
	if err != nil {
		return err
	}
	defer stores.Close()

	bus, err := openBus(ctx, cfg, logger)
	if err != nil {
		return err
	}
	defer bus.Close()

	domains := newCaches(cfg, configService, app, cache.Options{
		Store:     stores.cache,
		Revision:  revisionOf(configService),
		TTL:       cache.DefaultTTL,
		Logger:    logger,
		Publisher: bus,
	})
	domains.cleanup = newCleanup(stores.policies, configService, domains, bus, logger)
	domains.scans, domains.scanLoop = newScans(cfg, logger, stores.scans, domains.artifacts, bus)

	taskService, secretService, stopWorkflows, err := newWorkflowServices(ctx, cfg, app, configService, domains,
		task.NewPostgresRecords(stores.cache.Pool()), logger, bus, fence)
	if err != nil {
		return err
	}

	policies, scheduler := newPolicies(stores.policies, domains.cleanup, taskService, bus, logger)
	domains.policies = policies

	// The bus starts before pre-warming to announce the first commit, too.
	stopBus, err := startBus(ctx, cfg, logger, bus, configService, domains, taskService, secretService)
	if err != nil {
		return err
	}
	// Stop the workflows, which publish events, and then the event bus before
	// closing it, also if serving fails.
	defer func() { stopWorkflows(); stopBus() }()

	// Stops before the workflows, which run the cleanups and upgrades.
	defer startCleanup(ctx, scheduler, cfg.CleanupInterval)()
	defer startTalosReleases(ctx, app != nil, domains.talosReleaseService, taskService, logger)()

	go prewarm(ctx, logger, configService, domains.warmers()...)

	//nolint:contextcheck // The API reference parses its embedded specification without a request.
	mux, uiRouter, err := newMux(cfg, logger, configService, domains, taskService, secretService, bus)
	if err != nil {
		return err
	}

	handler, err := authenticate(ctx, cfg, logger, mux)
	if err != nil {
		return err
	}

	handler = traceRequests(logRequests(logger, handler))

	return serve(ctx, logger, newServer(cfg.Addr, handler, uiRouter.Close, bus.Shutdown))
}

// withFence adds to err that the workflows lost their lease, if that
// cancelled ctx.
func withFence(ctx context.Context, err error) error {
	cause := context.Cause(ctx)
	if errors.Is(cause, workflow.ErrFenced) {
		return errors.Join(err, cause)
	}

	return err
}

// flushTraces exports the spans that have not been exported yet and stops
// tracing.
func flushTraces(ctx context.Context, logger *slog.Logger, shutdown telemetry.Shutdown) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()

	err := shutdown(ctx)
	if err != nil {
		logger.WarnContext(ctx, "Failed to flush traces", slog.Any("error", err))
	}
}

// newMux registers the API, the event stream, the webhooks, the web
// interface, the configuration of the clients and the probes. The web interface is returned, too, as its event
// streams must be closed on shutdown.
func newMux(
	cfg *config,
	logger *slog.Logger,
	configService *configuration.Service,
	domains caches,
	taskService *task.Service,
	secretService *secret.Service,
	bus *eventbus.Postgres,
) (*http.ServeMux, *ui.Router, error) {
	mux := http.NewServeMux()
	registerAPI(mux, configService, domains, taskService, secretService)

	err := registerEvents(mux, cfg, bus, logger, argoCDEnabled(cfg) || rolloutEnabled(cfg))
	if err != nil {
		return nil, nil, err
	}

	uiRouter := ui.NewRouter(ui.Services{
		Configuration: configService,
		Services:      domains.services,
		Charts:        domains.charts,
		Clusters:      domains.clusters,
		Machines:      domains.machines,
		Artifacts:     domains.artifacts,
		Policies:      domains.policies,
		Scans:         domains.scans,
		Tasks:         taskService,
		Secrets:       secretService,
		Releases:      newReleases(),
		Caches:        domains.refreshes,
	}, logger, ui.DefaultHeartbeat)
	uiRouter.Register(mux)
	discovery.Register(mux, clientConfiguration(cfg))
	registerProbes(mux, configService)

	return mux, uiRouter, nil
}

// newReleases returns the cached releases of the platform repository, whose
// notes the web interface shows.
func newReleases() *selfupdate.Cache {
	return selfupdate.NewCache(selfupdate.NewClient(
		selfupdate.DefaultAPIURL,
		selfupdate.DefaultRepository,
		"up/"+version.String(),
		telemetry.NewHTTPClient(releasesTimeout),
	), selfupdate.DefaultCacheTTL)
}

// clientConfiguration returns the configuration that clients pull with
// `up config add`.
func clientConfiguration(cfg *config) discovery.ClientConfiguration {
	return discovery.New(version.String(), discovery.ClientConfigurationSpec{
		Authentication: cfg.ClientAuthentication,
	})
}

// caches are the domain services, served from the cache.
type caches struct {
	services *service.Cache
	charts   *chart.Cache
	clusters *cluster.Cache
	machines *machine.Cache
	// chartService plans chart upgrades, which need the current Chart.yaml
	// and upstream versions instead of the cached charts.
	chartService *chart.Service
	// serviceService plans chart releases, which need the current release
	// files instead of the cached instances.
	serviceService *service.Service
	// clusterService plans the upgrades of clusters, which need their current
	// meta.yaml and config patches instead of the cached clusters.
	clusterService *cluster.Service
	// talosReleaseService plans the TalosRelease tasks, which adopt new Talos
	// releases. It is nil without the go command, which upgrades the modules.
	talosReleaseService *talosrelease.Service
	// artifacts are served from a cache if a GitHub App is configured, as
	// the GitHub API does not serve packages anonymously.
	artifacts registry.Watcher
	// artifactVersions and artifactManifests are used to clean up the
	// artifacts. Both are nil without a GitHub App.
	artifactVersions  *registry.Repository
	artifactManifests *registry.Sizes
	// policies decide which versions of the artifacts are cleaned up. They
	// are stored in the database instead of being cached.
	policies *registry.Policies
	// cleanup executes the RegistryCleanup tasks, which apply the policies.
	// It is nil without a GitHub App.
	cleanup *registry.Cleanup
	// refreshes announces the refreshes of the caches by any replica to the
	// web interface.
	refreshes *pubsub.Broker[struct{}]
	// scans serves the vulnerability scans of the images, which are stored
	// in the database instead of a cache.
	scans *vulnerability.Service
	// scanLoop scans the images in the background, or is nil if scanning is
	// disabled.
	scanLoop *vulnerability.Loop
}

// registerAPI registers the API routes of every domain on mux.
func registerAPI(
	mux *http.ServeMux,
	configService *configuration.Service,
	domains caches,
	taskService *task.Service,
	secretService *secret.Service,
) {
	configuration.NewRouter(configService).Register(mux)
	service.NewRouter(domains.services).Register(mux)
	chart.NewRouter(domains.charts).Register(mux)
	cluster.NewRouter(domains.clusters).Register(mux)
	machine.NewRouter(domains.machines).Register(mux)
	registry.NewRouter(domains.artifacts, domains.policies).Register(mux)
	vulnerability.NewRouter(domains.scans).Register(mux)
	task.NewRouter(taskService).Register(mux)
	secret.NewRouter(secretService).Register(mux)
	identity.NewRouter().Register(mux)
}

// cachedArtifacts returns the cache of the artifacts, or nil without a
// GitHub App.
func (c caches) cachedArtifacts() *registry.Cache {
	artifacts, _ := c.artifacts.(*registry.Cache)

	return artifacts
}

// warmers returns the caches to fill on startup.
func (c caches) warmers() []warmer {
	warmers := []warmer{c.services, c.charts, c.clusters, c.machines}

	if artifacts := c.cachedArtifacts(); artifacts != nil {
		warmers = append(warmers, artifacts)
	}

	return warmers
}

// newCaches creates the domain services, which build their resources from
// the configuration or, given a GitHub App, from the GitHub API, and the
// caches in front of them.
func newCaches(
	cfg *config,
	configService *configuration.Service,
	app *configuration.GitHubApp,
	opts cache.Options,
) caches {
	var (
		artifacts         registry.Watcher = registry.Unconfigured{}
		artifactVersions  *registry.Repository
		artifactManifests *registry.Sizes
	)

	if app != nil {
		artifactVersions = registry.NewRepository(configService, app,
			cmp.Or(cfg.GitHubApp.APIURL, configuration.DefaultGitHubAPIURL))
		artifactManifests = registry.NewSizes(registry.DefaultRegistryURL)
		artifacts = registry.NewCache(registry.NewService(artifactVersions, artifactManifests), opts)
	}

	chartService := chart.NewService(
		chart.NewRepository(configService),
		helmrepo.NewDefaultRegistry(helmrepo.DefaultTTL),
		helmrepo.Newer,
	)

	serviceService := service.NewService(service.NewRepository(configService))
	// The clusters and patches follow the same Talos releases.
	talosReleases := releases.NewTags(releases.DefaultTTL)
	clusterService := cluster.NewService(
		cluster.NewRepository(configService),
		endoflife.NewClient(cfg.EndOfLifeURL, endoflife.DefaultTTL),
		talosReleases,
	)

	return caches{
		services:            service.NewCache(serviceService, opts),
		charts:              chart.NewCache(chartService, opts),
		chartService:        chartService,
		serviceService:      serviceService,
		clusterService:      clusterService,
		clusters:            cluster.NewCache(clusterService, opts),
		talosReleaseService: newTalosReleaseService(configService, talosReleases, opts.Logger),
		machines:            machine.NewCache(machine.NewService(machine.NewRepository(configService)), opts),
		artifacts:           artifacts,
		artifactVersions:    artifactVersions,
		artifactManifests:   artifactManifests,
		refreshes:           pubsub.NewBroker[struct{}](),
	}
}

// signalContext returns a context that is cancelled by the first SIGINT or
// SIGTERM, which is logged. The default behaviour is restored afterwards, so
// that a second signal terminates the process immediately instead of waiting
// for the drain.
func signalContext(logger *slog.Logger) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)

	go func() {
		select {
		case sig := <-signals:
			logger.InfoContext(ctx, "Received signal", slog.String("signal", sig.String()))
		case <-ctx.Done():
		}

		signal.Stop(signals)
		cancel()
	}()

	return ctx, cancel
}

// newServer creates a server that calls onShutdown when it starts shutting
// down. Request contexts deliberately do not derive from the signal context,
// so that in-flight requests are drained instead of cancelled. Long-lived
// requests like event streams must instead be ended by onShutdown.
func newServer(addr string, handler http.Handler, onShutdown ...func()) *http.Server {
	server := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
	}

	for _, f := range onShutdown {
		server.RegisterOnShutdown(f)
	}

	return server
}

// stores are the stores of the control plane in the database at
// UP_DATABASE_URL.
type stores struct {
	cache    *cache.Postgres
	policies *registry.Postgres
	scans    *vulnerability.Postgres
}

// openStores connects to the stores and migrates them. up does not start
// without them.
func openStores(ctx context.Context, cfg *config) (*stores, error) {
	opened := &stores{}

	var err error

	opened.cache, err = openStore(ctx, cfg)
	if err == nil {
		opened.policies, err = openPolicyStore(ctx, cfg)
	}

	if err == nil {
		opened.scans, err = openScanStore(ctx, cfg)
	}

	if err != nil {
		opened.Close()

		return nil, err
	}

	return opened, nil
}

// Close closes the stores that were opened.
func (s *stores) Close() {
	if s.scans != nil {
		s.scans.Close()
	}

	if s.policies != nil {
		s.policies.Close()
	}

	if s.cache != nil {
		s.cache.Close()
	}
}

// openStore connects to the database that caches the resources and migrates
// it.
func openStore(ctx context.Context, cfg *config) (*cache.Postgres, error) {
	ctx, cancel := context.WithTimeout(ctx, databaseTimeout)
	defer cancel()

	store, err := cache.OpenPostgres(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("failed to open cache: %w", err)
	}

	return store, nil
}

// newScans serves the vulnerability scans from store and, if scanning is
// enabled, creates the loop that scans the images in the background. Up still
// starts if the scanner cannot be created, without scanning.
func newScans(
	cfg *config,
	logger *slog.Logger,
	store *vulnerability.Postgres,
	artifacts registry.Reader,
	publisher eventbus.Publisher,
) (*vulnerability.Service, *vulnerability.Loop) {
	service := vulnerability.NewService(store)

	if !cfg.Scan.Enabled {
		return service, nil
	}

	if scannerName == "" {
		logger.Warn("Scanning images is enabled, but up was built without a scanner, build it with -tags scanner")

		return service, nil
	}

	scanner, err := scanners.New(scannerName, store, cfg.Scan.Dir)
	if err != nil {
		logger.Error("Failed to create scanner, images are not scanned", slog.Any("error", err))

		return service, nil
	}

	loop := vulnerability.NewLoop(scanner, store, artifacts, registry.NewSizes(registry.DefaultRegistryURL),
		vulnerability.LoopOptions{
			Interval:     cfg.Scan.Interval,
			MaxImageSize: cfg.Scan.MaxImageSize,
			Publisher:    publisher,
			Logger:       logger.With(slog.String("scanner", scanner.Name())),
		})

	return service, loop
}

// openScanStore connects to the database that stores the vulnerability scans
// and migrates it.
func openScanStore(ctx context.Context, cfg *config) (*vulnerability.Postgres, error) {
	ctx, cancel := context.WithTimeout(ctx, databaseTimeout)
	defer cancel()

	store, err := vulnerability.OpenPostgres(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("failed to open scans: %w", err)
	}

	return store, nil
}

// openPolicyStore connects to the database that stores the cleanup policies
// and migrates it. up does not start without it.
func openPolicyStore(ctx context.Context, cfg *config) (*registry.Postgres, error) {
	ctx, cancel := context.WithTimeout(ctx, databaseTimeout)
	defer cancel()

	store, err := registry.OpenPostgres(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("failed to open cleanup policies: %w", err)
	}

	return store, nil
}

// newCleanup creates the executor of the RegistryCleanup tasks, given a
// GitHub App. Without a GitHub App, there are no artifacts to clean up.
func newCleanup(
	store *registry.Postgres,
	configService *configuration.Service,
	domains caches,
	publisher eventbus.Publisher,
	logger *slog.Logger,
) *registry.Cleanup {
	if domains.artifactVersions == nil {
		return nil
	}

	return registry.NewCleanup(store, domains.artifactVersions, domains.artifactManifests, domains.cachedArtifacts(),
		configService, publisher, logger)
}

// newPolicies creates the cleanup policies and, given a cleanup, the
// scheduler that creates its tasks. Without a cleanup, runs cannot be
// scheduled.
func newPolicies(
	store *registry.Postgres,
	cleanup *registry.Cleanup,
	tasks *task.Service,
	publisher eventbus.Publisher,
	logger *slog.Logger,
) (*registry.Policies, *registry.CleanupScheduler) {
	opts := make([]registry.PolicyOption, 0, 2) //nolint:mnd // The publisher and the scheduler.
	opts = append(opts, registry.WithPolicyPublisher(publisher))

	if cleanup == nil {
		return registry.NewPolicies(store, logger, opts...), nil
	}

	scheduler := registry.NewCleanupScheduler(tasks, logger)

	return registry.NewPolicies(store, logger, append(opts, registry.WithCleanup(scheduler))...), scheduler
}

// startCleanup creates the task that applies the cleanup policies to the
// artifacts once per interval, unless scheduler is nil. The returned function
// stops creating them and waits until it stopped.
func startCleanup(ctx context.Context, scheduler *registry.CleanupScheduler, interval time.Duration) func() {
	if scheduler == nil {
		return func() {}
	}

	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	go func() {
		defer close(done)

		scheduler.Run(ctx, interval, registry.DefaultCleanupCheck)
	}()

	return func() {
		cancel()
		<-done
	}
}

// newTalosReleaseService creates the service that plans the TalosRelease
// tasks, which upgrade the installers of the patches and the root module with
// the go command, or nil if it is not installed.
func newTalosReleaseService(
	configService *configuration.Service,
	talosReleases talosrelease.ReleaseSource,
	logger *slog.Logger,
) *talosrelease.Service {
	toolchain, err := gomodule.NewToolchain(filepath.Join(os.TempDir(), "up-gomodule"))
	if err != nil {
		logger.Warn("Patches are not upgraded", slog.Any("error", err))

		return nil
	}

	pkgs := talosrelease.NewTalosPkgs(telemetry.NewHTTPClient(talosContentTimeout), talosrelease.DefaultTalosContentURL)

	return talosrelease.NewService(configService, talosReleases, pkgs, toolchain)
}

// startTalosReleases creates the TalosRelease task of every newer stable
// Talos release, unless releases is nil or tasks are not enabled, as they open
// pull requests as the GitHub App. The returned function stops creating them
// and waits until it stopped.
func startTalosReleases(ctx context.Context, enabled bool, releases *talosrelease.Service, tasks *task.Service,
	logger *slog.Logger,
) func() {
	if !enabled || releases == nil {
		return func() {}
	}

	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	go func() {
		defer close(done)

		talosrelease.NewScheduler(releases, tasks, logger).Run(ctx, talosrelease.DefaultCheck)
	}()

	return func() {
		cancel()
		<-done
	}
}

// newWorkflowEngine creates the engine that runs the workflows of tasks
// durably in the database. The workflows outlive ctx, so that they are
// stopped by a shutdown and taken over by another replica or resumed on the
// next start instead of failing. Every replica is an executor of its own,
// identified by its hostname, which is the name of its pod.
func newWorkflowEngine(
	ctx context.Context,
	cfg *config,
	logger *slog.Logger,
	onFenced func(cause error),
) (*workflow.DBOS, error) {
	engine, err := workflow.NewDBOS(context.WithoutCancel(ctx), workflow.DBOSConfig{
		AppName:     workflowApp,
		DatabaseURL: cfg.DatabaseURL,
		Version:     workflowAppVersion(version.String()),
		OnFenced:    onFenced,
		Logger:      logger.With(slog.String("component", "workflow")),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to open workflows: %w", err)
	}

	return engine, nil
}

// launchWorkflows resumes the workflows that are in flight and runs new ones.
// The returned function stops them, so that the next start resumes them.
func launchWorkflows(ctx context.Context, logger *slog.Logger, engine *workflow.DBOS) (func(), error) {
	err := engine.Launch()
	if err != nil {
		return nil, err //nolint:wrapcheck // The engine describes the error.
	}

	return func() {
		err := engine.Shutdown(shutdownTimeout) //nolint:contextcheck // The workflows stop once ctx ended.
		if err != nil {
			logger.WarnContext(ctx, "Failed to stop workflows", slog.Any("error", err))
		}
	}, nil
}

// revisionOf returns the revision of the configuration served by
// configService, which the cache compares the cached resources with.
func revisionOf(configService *configuration.Service) cache.RevisionFunc {
	return func(ctx context.Context) (cache.Revision, error) {
		revision, err := configService.Revision(ctx)
		if err != nil {
			return cache.Revision{}, fmt.Errorf("failed to get revision: %w", err)
		}

		return cache.Revision{Commit: revision.Commit, CommittedAt: revision.CommittedAt}, nil
	}
}

// warmer is a cache that can be filled ahead of the first request.
type warmer interface {
	Warm(ctx context.Context) error
}

// prewarm loads the configuration and then fills the caches of the resources
// derived from it without blocking startup, so that the first requests are
// fast. Readiness is reported once the configuration has been loaded.
func prewarm(ctx context.Context, logger *slog.Logger, configService *configuration.Service, caches ...warmer) {
	err := configService.Warm(ctx)
	if err != nil {
		logger.ErrorContext(ctx, "Failed to pre-warm configuration", slog.Any("error", err))

		return
	}

	for _, cache := range caches {
		err := cache.Warm(ctx)
		if err != nil {
			logger.WarnContext(ctx, "Failed to pre-warm cache", slog.Any("error", err))
		}
	}
}

// newConfigService creates the configuration service. It reads the repository
// as the GitHub App, which is also returned, or anonymously without one.
func newConfigService(cfg *config, logger *slog.Logger) (*configuration.Service, *configuration.GitHubApp, error) {
	app, err := newGitHubApp(cfg)
	if err != nil {
		return nil, nil, err
	}

	// Before the first fetch, as the HTTP client of Git is process-wide.
	configuration.TraceGitRequests()

	var auth configuration.Authenticator = configuration.Anonymous{}
	if app != nil {
		auth = app
	}

	return configuration.NewService(
		configuration.NewGitRepository(cfg.GitURL, cfg.GitBranch, auth),
		logger,
		cfg.GitMaxAge,
	), app, nil
}

// newGitHubApp returns nil if no GitHub App is configured.
func newGitHubApp(cfg *config) (*configuration.GitHubApp, error) {
	if cfg.GitHubApp == nil {
		return nil, nil //nolint:nilnil // A missing GitHub App is valid.
	}

	app, err := configuration.NewGitHubApp(
		cfg.GitHubApp.AppID,
		cfg.GitHubApp.InstallationID,
		cfg.GitHubApp.PrivateKey,
		cfg.GitHubApp.APIURL,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to configure GitHub App: %w", err)
	}

	return app, nil
}

// newTaskService creates the task service, which opens the pull requests of
// tasks in workflows run by engine. Tasks open pull requests as the GitHub
// App, so without one they can only be listed, which shows none.
func newTaskService(
	cfg *config,
	app *configuration.GitHubApp,
	domains caches,
	engine workflow.Engine,
	records task.Records,
	executors task.Executors,
	logger *slog.Logger,
	publisher eventbus.Publisher,
) (*task.Service, error) {
	drivers := task.Drivers{
		task.ChartUpgrade:      task.NewChartUpgradeDriver(domains.chartService),
		task.ChartRelease:      task.NewChartReleaseDriver(domains.serviceService),
		task.KubernetesUpgrade: task.NewKubernetesUpgradeDriver(domains.clusterService),
		task.TalosUpgrade: task.NewTalosUpgradeDriver(domains.clusterService,
			helmrepo.NewOCIDriver(telemetry.NewHTTPClient(registryTimeout))),
	}

	if domains.talosReleaseService != nil {
		drivers[task.TalosRelease] = talosrelease.NewDriver(domains.talosReleaseService)
	}

	var store task.Store

	if app != nil {
		apiURL := cmp.Or(cfg.GitHubApp.APIURL, configuration.DefaultGitHubAPIURL)

		github, err := task.NewGitHub(apiURL, cfg.GitURL, cfg.GitBranch, app)
		if err != nil {
			return nil, fmt.Errorf("failed to configure tasks: %w", err)
		}

		store = github
	}

	taskService, err := task.NewService(store, records, drivers, engine, logger,
		task.WithPublisher(publisher), task.WithExecutors(executors))
	if err != nil {
		return nil, fmt.Errorf("failed to create task service: %w", err)
	}

	return taskService, nil
}

// newWorkflowServices creates the services that change the platform on
// behalf of users: the tasks, which open pull requests or roll out clusters
// in durable workflows, and the secrets, which are stored by the
// secret provider. Both publish
// their changes. It launches the workflows, which resumes those in flight,
// and returns the function that stops them. The workflows publish events, so
// they must be stopped before the event bus is closed.
func newWorkflowServices(
	ctx context.Context,
	cfg *config,
	app *configuration.GitHubApp,
	configService *configuration.Service,
	domains caches,
	records task.Records,
	logger *slog.Logger,
	publisher eventbus.Publisher,
	onFenced func(cause error),
) (*task.Service, *secret.Service, func(), error) {
	engine, err := newWorkflowEngine(ctx, cfg, logger, onFenced)
	if err != nil {
		return nil, nil, nil, err
	}

	// The workflows of the services must be registered before the launch.
	// They run later, in contexts of the engine that continue the trace of
	// the request that started them.
	// Rollouts read the secret bundles of clusters.
	secretService := newSecretService(cfg, domains.services, logger, publisher)
	executors := rolloutExecutors(cfg, configService, secretService, logger)

	// Without a GitHub App, there is no cleanup.
	if domains.cleanup != nil {
		executors[task.RegistryCleanup] = domains.cleanup
	}

	//nolint:contextcheck // Registering the workflows does not run them.
	taskService, err := newTaskService(cfg, app, domains, engine, records, executors, logger, publisher)
	if err != nil {
		return nil, nil, nil, err
	}

	stop, err := launchWorkflows(ctx, logger, engine)
	if err != nil {
		return nil, nil, nil, err
	}

	return taskService, secretService, stop, nil
}

// secretProviders registers the drivers of the secret providers that
// UP_SECRET_MANAGER_PROVIDER selects from.
//
//nolint:gochecknoglobals // A fixed registry of drivers.
var secretProviders = secret.Registry{
	infisical.Name: infisical.Factory,
}

// newSecretService creates the secret service. The secret provider reads
// its own configuration from the environment. Without a provider, secrets
// can neither be listed nor changed. A provider that cannot be configured
// disables secrets, too, as the control plane must stay available without
// them, such as before the credentials of the provider were synced.
func newSecretService(
	cfg *config,
	instances secret.InstanceLister,
	logger *slog.Logger,
	publisher eventbus.Publisher,
) *secret.Service {
	provider, err := secretProviders.New(cfg.SecretProvider, os.Getenv)
	if err != nil {
		logger.Error("Failed to configure secret provider, secrets are disabled", slog.Any("error", err))

		provider = secret.Unconfigured{}
	}

	return secret.NewService(provider, instances, logger, secret.WithPublisher(publisher))
}

// authenticate requires users to sign in to everything but the probes, the
// landing page, the static assets, the API reference, the configuration of
// the clients and the webhooks, which are authenticated by their signature.
// The API reference documents the public repository, and its requests are
// authenticated by the API. There is no way to turn it off, not even for
// local development.
func authenticate(ctx context.Context, cfg *config, logger *slog.Logger, mux *http.ServeMux) (http.Handler, error) {
	authenticator, err := auth.New(ctx, cfg.OIDC, logger)
	if err != nil {
		return nil, fmt.Errorf("failed to configure authentication: %w", err)
	}

	authenticator.Register(mux)

	return authenticator.Require(traceRoutes(mux), "/healthz", "/readyz", "/{$}", "/app/static/", "GET /docs", "/docs/",
		"GET "+discovery.Path, "POST "+webhook.GitHubPath), nil
}

func registerProbes(mux *http.ServeMux, configService *configuration.Service) {
	mux.HandleFunc("GET /healthz", func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusOK)
	})

	mux.HandleFunc("GET /readyz", func(writer http.ResponseWriter, _ *http.Request) {
		if !configService.Ready() {
			writer.WriteHeader(http.StatusServiceUnavailable)

			return
		}

		writer.WriteHeader(http.StatusOK)
	})
}

// serve runs the server until ctx is cancelled and then shuts it down.
func serve(ctx context.Context, logger *slog.Logger, server *http.Server) error {
	errs := make(chan error, 1)

	go func() {
		logger.InfoContext(ctx, "Starting server", slog.String("addr", server.Addr))

		errs <- server.ListenAndServe()
	}()

	select {
	case err := <-errs:
		return fmt.Errorf("failed to serve: %w", err)
	case <-ctx.Done():
	}

	logger.InfoContext(ctx, "Shutting down server")

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()

	err := server.Shutdown(shutdownCtx)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("failed to shut down server: %w", err)
	}

	return nil
}
