// Package main provides up, the monolithic control plane of the platform.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/nicklasfrahm-dev/platform/pkg/auth"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/chart"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/machine"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
	"github.com/nicklasfrahm-dev/platform/pkg/endoflife"
	"github.com/nicklasfrahm-dev/platform/pkg/helmrepo"
	"github.com/nicklasfrahm-dev/platform/pkg/releases"
	"github.com/nicklasfrahm-dev/platform/pkg/ui"
)

func main() {
	err := run()
	if err != nil {
		slog.Error("Failed to run", slog.Any("error", err))
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		return err
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	auth, err := newAuthenticator(cfg)
	if err != nil {
		return err
	}

	configService := configuration.NewService(
		configuration.NewGitRepository(cfg.GitURL, cfg.GitBranch, auth),
		logger,
		cfg.GitMaxAge,
	)
	serviceService := service.NewService(service.NewRepository(configService))
	chartService := chart.NewService(
		chart.NewRepository(configService),
		helmrepo.NewDefaultRegistry(helmrepo.DefaultTTL),
		helmrepo.Newer,
	)
	clusterService := cluster.NewService(
		cluster.NewRepository(configService),
		endoflife.NewClient(cfg.EndOfLifeURL, endoflife.DefaultTTL),
		releases.NewTags(releases.DefaultTTL),
	)

	machineService := machine.NewService(machine.NewRepository(configService))

	go prewarm(ctx, logger, configService, chartService, clusterService)

	mux := http.NewServeMux()
	configuration.NewRouter(configService).Register(mux)
	service.NewRouter(serviceService).Register(mux)
	chart.NewRouter(chartService).Register(mux)
	cluster.NewRouter(clusterService).Register(mux)
	machine.NewRouter(machineService).Register(mux)
	ui.NewRouter(ui.Services{
		Configuration: configService,
		Services:      serviceService,
		Charts:        chartService,
		Clusters:      clusterService,
		Machines:      machineService,
	}, logger, ui.DefaultHeartbeat).Register(mux)
	registerProbes(mux, configService)
	mux.Handle("GET /{$}", http.RedirectHandler("/app/", http.StatusFound))

	handler, err := authenticate(ctx, cfg, logger, mux)
	if err != nil {
		return err
	}

	return serve(ctx, logger, newServer(ctx, cfg.Addr, logRequests(logger, handler)))
}

// newServer creates a server whose request contexts derive from ctx, so that
// event streams end on shutdown instead of blocking it.
func newServer(ctx context.Context, addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		BaseContext:       func(_ net.Listener) context.Context { return ctx },
	}
}

// prewarm loads the configuration and then the external data derived from it
// without blocking startup, so that the first requests are fast. Readiness is
// reported once the configuration has been loaded.
func prewarm(
	ctx context.Context,
	logger *slog.Logger,
	configService *configuration.Service,
	chartService *chart.Service,
	clusterService *cluster.Service,
) {
	err := configService.Warm(ctx)
	if err != nil {
		logger.ErrorContext(ctx, "Failed to pre-warm configuration", slog.Any("error", err))

		return
	}

	// Upstream versions and lifecycles are cached by their clients.
	_, err = chartService.List(ctx)
	if err != nil {
		logger.WarnContext(ctx, "Failed to pre-warm charts", slog.Any("error", err))
	}

	_, err = clusterService.List(ctx)
	if err != nil {
		logger.WarnContext(ctx, "Failed to pre-warm clusters", slog.Any("error", err))
	}
}

//nolint:ireturn // The implementation depends on the configuration.
func newAuthenticator(cfg *config) (configuration.Authenticator, error) {
	if cfg.GitHubApp == nil {
		return configuration.Anonymous{}, nil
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

// authenticate requires users to sign in to everything but the probes, the
// static assets and the signed out page if OpenID Connect is configured.
func authenticate(ctx context.Context, cfg *config, logger *slog.Logger, mux *http.ServeMux) (http.Handler, error) {
	if cfg.OIDC == nil {
		logger.WarnContext(ctx, "Authentication is disabled, set UP_OIDC_ISSUER_URL to enable it")

		return mux, nil
	}

	authenticator, err := auth.New(ctx, *cfg.OIDC, logger)
	if err != nil {
		return nil, fmt.Errorf("failed to configure authentication: %w", err)
	}

	authenticator.Register(mux)

	return authenticator.Require(mux, "/healthz", "/readyz", "/app/static/", auth.SignedOutPath), nil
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
