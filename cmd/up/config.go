package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"
)

const (
	defaultAddr     = ":8080"
	defaultGitURL   = "https://github.com/nicklasfrahm-dev/platform.git"
	defaultBranch   = "main"
	defaultMaxAge   = time.Minute
	shutdownTimeout = 15 * time.Second
	readTimeout     = 10 * time.Second
	writeTimeout    = 30 * time.Second
	idleTimeout     = 2 * time.Minute
)

var errIncompleteGitHubApp = errors.New(
	"UP_GITHUB_APP_ID, UP_GITHUB_APP_INSTALLATION_ID and UP_GITHUB_APP_PRIVATE_KEY_FILE must be set together",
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
}

type gitHubAppConfig struct {
	AppID          int64
	InstallationID int64
	PrivateKey     []byte
	APIURL         string
}

func loadConfig() (*config, error) {
	cfg := &config{
		Addr:      envOr("UP_ADDR", defaultAddr),
		GitURL:    envOr("UP_GIT_URL", defaultGitURL),
		GitBranch: envOr("UP_GIT_BRANCH", defaultBranch),
		GitMaxAge: defaultMaxAge,
	}

	err := cfg.LogLevel.UnmarshalText([]byte(envOr("UP_LOG_LEVEL", "info")))
	if err != nil {
		return nil, fmt.Errorf("invalid UP_LOG_LEVEL: %w", err)
	}

	if value := os.Getenv("UP_GIT_MAX_AGE"); value != "" {
		cfg.GitMaxAge, err = time.ParseDuration(value)
		if err != nil {
			return nil, fmt.Errorf("invalid UP_GIT_MAX_AGE: %w", err)
		}
	}

	cfg.GitHubApp, err = loadGitHubAppConfig()
	if err != nil {
		return nil, err
	}

	return cfg, nil
}

// loadGitHubAppConfig returns nil if no GitHub App is configured, in which
// case the repository is accessed anonymously.
func loadGitHubAppConfig() (*gitHubAppConfig, error) {
	appID := os.Getenv("UP_GITHUB_APP_ID")
	installationID := os.Getenv("UP_GITHUB_APP_INSTALLATION_ID")
	keyFile := os.Getenv("UP_GITHUB_APP_PRIVATE_KEY_FILE")

	if appID == "" && installationID == "" && keyFile == "" {
		return nil, nil //nolint:nilnil // A missing GitHub App is valid.
	}

	if appID == "" || installationID == "" || keyFile == "" {
		return nil, errIncompleteGitHubApp
	}

	cfg := &gitHubAppConfig{APIURL: os.Getenv("UP_GITHUB_API_URL")}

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

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}

	return fallback
}
