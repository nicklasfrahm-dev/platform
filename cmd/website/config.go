package main

import (
	"cmp"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content/dir"
	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/web"
	"github.com/nicklasfrahm-dev/platform/pkg/auth"
)

const (
	defaultAddr     = ":8080"
	defaultURL      = "https://nicklasfrahm.dev"
	defaultIssuer   = "https://auth.nicklasfrahm.dev"
	defaultClientID = "website"
	defaultRedirect = "http://localhost:8080/admin/"
	// defaultStore reads the content from the checkout during development.
	// The image reads it from GitHub instead.
	defaultStore    = dir.Name
	shutdownTimeout = 15 * time.Second
	readTimeout     = 10 * time.Second
	writeTimeout    = 30 * time.Second
	idleTimeout     = 2 * time.Minute
)

// config is the configuration of the website, read from the environment.
type config struct {
	// Addr is the address the HTTP server listens on.
	Addr string
	// LogLevel is the minimum level of log records.
	LogLevel slog.Level
	// URL is the public URL of the website, which names it and is used in the
	// canonical URLs and the feed.
	URL string
	// Store is the driver of the content store, which reads its own
	// WEBSITE_* variables.
	Store string
	// OIDC configures the sign in of the editor. It is always required, also
	// for local development, and defaults to Dex.
	OIDC auth.Config
}

// loadConfig reads the configuration via getenv, which is os.Getenv outside
// of tests.
func loadConfig(getenv func(string) string) (*config, error) {
	cfg := &config{
		Addr:  cmp.Or(getenv("WEBSITE_ADDR"), defaultAddr),
		URL:   cmp.Or(getenv("WEBSITE_URL"), defaultURL),
		Store: cmp.Or(getenv("WEBSITE_CONTENT_STORE"), defaultStore),
		OIDC: auth.Config{
			IssuerURL:     cmp.Or(getenv("WEBSITE_OIDC_ISSUER_URL"), defaultIssuer),
			ClientID:      cmp.Or(getenv("WEBSITE_OIDC_CLIENT_ID"), defaultClientID),
			RedirectURL:   cmp.Or(getenv("WEBSITE_OIDC_REDIRECT_URL"), defaultRedirect),
			AllowedGroups: splitList(getenv("WEBSITE_OIDC_ALLOWED_GROUPS")),
			Paths:         web.Paths,
			CookiePrefix:  web.CookiePrefix,
		},
	}

	err := cfg.LogLevel.UnmarshalText([]byte(cmp.Or(getenv("WEBSITE_LOG_LEVEL"), "info")))
	if err != nil {
		return nil, fmt.Errorf("invalid WEBSITE_LOG_LEVEL: %w", err)
	}

	return cfg, nil
}

// splitList splits a comma-separated list and drops empty items.
func splitList(value string) []string {
	var items []string

	for item := range strings.SplitSeq(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}

	return items
}
