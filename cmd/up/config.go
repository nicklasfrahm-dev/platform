package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/auth"
	"github.com/nicklasfrahm-dev/platform/pkg/endoflife"
)

const (
	defaultAddr     = ":8080"
	defaultGitURL   = "https://github.com/nicklasfrahm-dev/platform.git"
	defaultBranch   = "main"
	defaultMaxAge   = time.Minute
	defaultIssuer   = "https://auth.nicklasfrahm.dev"
	defaultClientID = "up"
	defaultRedirect = "http://localhost:8080/"
	shutdownTimeout = 15 * time.Second
	readTimeout     = 10 * time.Second
	writeTimeout    = 30 * time.Second
	idleTimeout     = 2 * time.Minute
	databaseTimeout = 30 * time.Second
)

var (
	errIncompleteGitHubApp = errors.New(
		"UP_GITHUB_APP_ID, UP_GITHUB_APP_INSTALLATION_ID and UP_GITHUB_APP_PRIVATE_KEY_FILE must be set together",
	)
	errMissingDatabaseURL = errors.New("UP_DATABASE_URL must be set")
)

// config is the configuration of the server, read from the environment.
type config struct {
	// Addr is the address the HTTP server listens on.
	Addr string
	// LogLevel is the minimum level of log records.
	LogLevel slog.Level
	// GitURL is the URL of the platform GitOps repository.
	GitURL string
	// GitBranch is the branch of the repository to serve.
	GitBranch string
	// GitMaxAge is how long a snapshot is served without revalidation.
	GitMaxAge time.Duration
	// GitHubApp holds the optional GitHub App credentials.
	GitHubApp *gitHubAppConfig
	// EndOfLifeURL is the base URL of the endoflife.date API.
	EndOfLifeURL string
	// DatabaseURL is the PostgreSQL database that caches the resources. It is
	// required.
	DatabaseURL string
	// OIDC configures the sign in. It is always required, also for local
	// development, and defaults to Dex.
	OIDC auth.Config
}

type gitHubAppConfig struct {
	AppID          int64
	InstallationID int64
	PrivateKey     []byte
	APIURL         string
}

// loadConfig reads the configuration via getenv, which is os.Getenv outside
// of tests.
func loadConfig(getenv func(string) string) (*config, error) {
	envOr := func(key, fallback string) string {
		if value := getenv(key); value != "" {
			return value
		}

		return fallback
	}

	cfg := &config{
		Addr:         envOr("UP_ADDR", defaultAddr),
		GitURL:       envOr("UP_GIT_URL", defaultGitURL),
		GitBranch:    envOr("UP_GIT_BRANCH", defaultBranch),
		GitMaxAge:    defaultMaxAge,
		EndOfLifeURL: envOr("UP_ENDOFLIFE_URL", endoflife.DefaultURL),
		DatabaseURL:  getenv("UP_DATABASE_URL"),
	}

	if cfg.DatabaseURL == "" {
		return nil, errMissingDatabaseURL
	}

	err := cfg.LogLevel.UnmarshalText([]byte(envOr("UP_LOG_LEVEL", "info")))
	if err != nil {
		return nil, fmt.Errorf("invalid UP_LOG_LEVEL: %w", err)
	}

	if value := getenv("UP_GIT_MAX_AGE"); value != "" {
		cfg.GitMaxAge, err = time.ParseDuration(value)
		if err != nil {
			return nil, fmt.Errorf("invalid UP_GIT_MAX_AGE: %w", err)
		}
	}

	cfg.GitHubApp, err = loadGitHubAppConfig(getenv)
	if err != nil {
		return nil, err
	}

	cfg.OIDC = auth.Config{
		IssuerURL:     envOr("UP_OIDC_ISSUER_URL", defaultIssuer),
		ClientID:      envOr("UP_OIDC_CLIENT_ID", defaultClientID),
		RedirectURL:   envOr("UP_OIDC_REDIRECT_URL", defaultRedirect),
		AllowedGroups: splitList(getenv("UP_OIDC_ALLOWED_GROUPS")),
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

// loadGitHubAppConfig returns nil if no GitHub App is configured, in which
// case the repository is accessed anonymously.
func loadGitHubAppConfig(getenv func(string) string) (*gitHubAppConfig, error) {
	appID := getenv("UP_GITHUB_APP_ID")
	installationID := getenv("UP_GITHUB_APP_INSTALLATION_ID")
	keyFile := getenv("UP_GITHUB_APP_PRIVATE_KEY_FILE")

	if appID == "" && installationID == "" && keyFile == "" {
		return nil, nil //nolint:nilnil // A missing GitHub App is valid.
	}

	if appID == "" || installationID == "" || keyFile == "" {
		return nil, errIncompleteGitHubApp
	}

	cfg := &gitHubAppConfig{APIURL: getenv("UP_GITHUB_API_URL")}

	var err error

	cfg.AppID, err = strconv.ParseInt(appID, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid UP_GITHUB_APP_ID: %w", err)
	}

	cfg.InstallationID, err = strconv.ParseInt(installationID, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid UP_GITHUB_APP_INSTALLATION_ID: %w", err)
	}

	cfg.PrivateKey, err = os.ReadFile(keyFile) //nolint:gosec // The path is configured by the operator.
	if err != nil {
		return nil, fmt.Errorf("failed to read UP_GITHUB_APP_PRIVATE_KEY_FILE: %w", err)
	}

	return cfg, nil
}
