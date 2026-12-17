// Package main provides website, which serves the personal website and blog
// of nicklasfrahm.dev and its editor at /admin/. The content is managed as
// Markdown and YAML files, see the content package.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/lmittmann/tint"
	"golang.org/x/term"

	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content"
	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content/dir"
	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content/github"
	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/web"
	"github.com/nicklasfrahm-dev/platform/pkg/auth"
	"github.com/nicklasfrahm-dev/platform/pkg/telemetry"
	"github.com/nicklasfrahm-dev/platform/pkg/version"
)

// authRetryInterval is how long the editor waits before discovering the
// issuer again.
const authRetryInterval = 15 * time.Second

// stores registers the drivers of the content stores that
// WEBSITE_CONTENT_STORE selects from.
//
//nolint:gochecknoglobals // A fixed registry of drivers.
var stores = content.Registry{
	dir.Name:    dir.Factory,
	github.Name: github.Factory,
}

func main() {
	err := run()
	if err != nil {
		slog.Error("Failed to run website", slog.Any("error", err))
		os.Exit(1)
	}
}

// run serves the website until it receives SIGINT or SIGTERM.
func run() error {
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		return err
	}

	logger := newLogger(os.Stdout, cfg.LogLevel)
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Tracing is enabled by the OTEL_* variables, such as those of the
	// service chart.
	shutdownTracing, err := telemetry.Setup(ctx, os.Getenv, logger, "website", version.String())
	if err != nil {
		return fmt.Errorf("failed to configure tracing: %w", err)
	}

	defer flushTraces(ctx, logger, shutdownTracing)

	store, err := stores.New(cfg.Store, os.Getenv, logger)
	if err != nil {
		return fmt.Errorf("failed to open content: %w", err)
	}

	server, err := web.New(content.NewService(store, logger), cfg.URL, logger)
	if err != nil {
		return fmt.Errorf("failed to configure website: %w", err)
	}

	go web.Warm(ctx, store, logger)

	mux := http.NewServeMux()

	err = server.Register(mux)
	if err != nil {
		return fmt.Errorf("failed to configure website: %w", err)
	}

	editor := &editor{}
	go editor.start(ctx, cfg.OIDC, server, logger)

	mux.Handle(web.AdminPath, editor)

	handler := traceRequests(logRequests(logger, secureHeaders(traceRoutes(mux))))

	logger.InfoContext(ctx, "Starting website",
		slog.String("version", version.String()), slog.String("store", store.Name()))

	return serve(ctx, logger, &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
	})
}

// editor serves the editor once the issuer has been discovered, so that the
// website is served even while the issuer is unavailable.
type editor struct {
	handler atomic.Pointer[http.Handler]
}

func (e *editor) ServeHTTP(writer http.ResponseWriter, req *http.Request) {
	handler := e.handler.Load()
	if handler == nil {
		writer.Header().Set("Retry-After", "15")
		http.Error(writer, "The editor is unavailable, as the sign in is not configured yet.",
			http.StatusServiceUnavailable)

		return
	}

	(*handler).ServeHTTP(writer, req)
}

// start discovers the issuer until it succeeds or ctx is cancelled. ctx must
// outlive the editor, as the signing keys of the issuer are fetched with it.
func (e *editor) start(ctx context.Context, cfg auth.Config, server *web.Server, logger *slog.Logger) {
	for {
		authenticator, err := auth.New(ctx, cfg, logger)
		if err == nil {
			handler := server.AdminHandler(authenticator)
			e.handler.Store(&handler)

			return
		}

		logger.WarnContext(ctx, "Failed to configure sign in of the editor, retrying",
			slog.Duration("interval", authRetryInterval), slog.Any("error", err))

		select {
		case <-ctx.Done():
			return
		case <-time.After(authRetryInterval):
		}
	}
}

// newLogger returns the logger of the website, which writes to writer. On a
// terminal, such as during development, logs are human readable, otherwise
// they are JSON for log collectors.
func newLogger(writer io.Writer, level slog.Leveler) *slog.Logger {
	if file, ok := writer.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		return slog.New(tint.NewTextHandler(writer, &tint.Options{Level: level, TimeFormat: time.Kitchen}))
	}

	return slog.New(slog.NewJSONHandler(writer, &slog.HandlerOptions{Level: level}))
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

// serve runs the server until ctx is cancelled and then shuts it down,
// draining the requests in flight.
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
