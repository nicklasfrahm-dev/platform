package serve

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/auth"
	"github.com/nicklasfrahm-dev/platform/pkg/discovery"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/vulnerability"
	"github.com/nicklasfrahm-dev/platform/pkg/endoflife"
	"k8s.io/apimachinery/pkg/api/resource"
)

const (
	defaultAddr     = ":8080"
	defaultGitURL   = "https://github.com/nicklasfrahm-dev/platform.git"
	defaultBranch   = "main"
	defaultMaxAge   = time.Minute
	defaultIssuer   = "https://auth.nicklasfrahm.dev"
	defaultClientID = "up"
	// defaultScanDir keeps the files of the scanner.
	defaultScanDir  = "/var/lib/up/scan"
	defaultRedirect = "http://localhost:8080/"
	// defaultClientRedirect is the loopback redirect of the CLI, registered
	// with Dex next to defaultRedirect.
	defaultClientRedirect = "http://localhost:18080/callback"
	shutdownTimeout       = 15 * time.Second
	readTimeout           = 10 * time.Second
	writeTimeout          = 30 * time.Second
	idleTimeout           = 2 * time.Minute
	databaseTimeout       = 30 * time.Second
	// releasesTimeout bounds listing the releases for the release notes.
	releasesTimeout = 10 * time.Second
	// registryTimeout bounds the requests of a TalosUpgrade task that check
	// that its installer images are published.
	registryTimeout = 10 * time.Second
	// talosContentTimeout bounds reading the pkgs version of a Talos release
	// for a TalosRelease task.
	talosContentTimeout = 10 * time.Second
)

var (
	errIncompleteGitHubApp = errors.New(
		"UP_GITHUB_APP_ID, UP_GITHUB_APP_INSTALLATION_ID and UP_GITHUB_APP_PRIVATE_KEY or " +
			"UP_GITHUB_APP_PRIVATE_KEY_FILE must be set together",
	)
	errAmbiguousPrivateKey = errors.New(
		"only one of UP_GITHUB_APP_PRIVATE_KEY and UP_GITHUB_APP_PRIVATE_KEY_FILE may be set",
	)
	errMissingDatabaseURL = errors.New("UP_DATABASE_URL must be set")
	errInvalidInterval    = errors.New("UP_CLEANUP_INTERVAL must be positive")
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
	// CleanupInterval is how often the cleanup policies of the registry are
	// applied.
	CleanupInterval time.Duration
	// GitHubApp holds the optional GitHub App credentials.
	GitHubApp *gitHubAppConfig
	// GitHubWebhookSecret verifies the webhooks of the GitHub App. Without
	// it, webhooks are not received and new commits are only noticed by
	// polling.
	GitHubWebhookSecret []byte
	// ArgoCDTokenFile is the projected service account token that
	// authenticates up to the gateways in front of the webhooks of ArgoCD,
	// which up forwards the pushes of the GitHub App to. Without it or
	// without webhooks, ArgoCD notices new commits by polling.
	ArgoCDTokenFile string
	// TalosRollout rolls out the clusters that the pushes of the GitHub App
	// change, whose secret bundles were imported with `up cluster import`.
	// It requires webhooks, a secret provider and talosctl.
	TalosRollout bool
	// EndOfLifeURL is the base URL of the endoflife.date API.
	EndOfLifeURL string
	// DatabaseURL is the PostgreSQL database that caches the resources. It is
	// required.
	DatabaseURL string
	// OIDC configures the sign in. It is always required, also for local
	// development, and defaults to Dex.
	OIDC auth.Config
	// ClientAuthentication is how clients authenticate, which they pull from
	// the server. It defaults to the OIDC settings of the server.
	ClientAuthentication discovery.Authentication
	// SecretProvider is the name of the secret provider that up proxies the
	// secrets of services to, such as infisical, which reads its own
	// UP_SECRET_MANAGER_<PROVIDER>_* variables. Without it, secret management is disabled.
	SecretProvider string
	// Scan configures the scans of the images in the registry for
	// vulnerabilities.
	Scan scanConfig
}

// scanConfig configures the scans of the images in the registry, which run
// in the background on one replica.
type scanConfig struct {
	// Enabled scans images. It requires a binary built with the scanner tag.
	Enabled bool
	// Dir keeps the files of the scanner, such as its vulnerability
	// database.
	Dir string
	// Interval is how often images are scanned.
	Interval time.Duration
	// MaxImageSize is the compressed size in bytes of the largest image that
	// is scanned.
	MaxImageSize int64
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
		Addr:            envOr("UP_ADDR", defaultAddr),
		GitURL:          envOr("UP_GIT_URL", defaultGitURL),
		GitBranch:       envOr("UP_GIT_BRANCH", defaultBranch),
		GitMaxAge:       defaultMaxAge,
		EndOfLifeURL:    envOr("UP_ENDOFLIFE_URL", endoflife.DefaultURL),
		DatabaseURL:     getenv("UP_DATABASE_URL"),
		SecretProvider:  getenv("UP_SECRET_MANAGER_PROVIDER"),
		ArgoCDTokenFile: getenv("UP_ARGOCD_TOKEN_FILE"),
	}

	if cfg.DatabaseURL == "" {
		return nil, errMissingDatabaseURL
	}

	err := cfg.LogLevel.UnmarshalText([]byte(envOr("UP_LOG_LEVEL", "warn")))
	if err != nil {
		return nil, fmt.Errorf("invalid UP_LOG_LEVEL: %w", err)
	}

	err = loadDurations(cfg, getenv)
	if err != nil {
		return nil, err
	}

	err = loadPushConfig(cfg, getenv)
	if err != nil {
		return nil, err
	}

	err = loadIntegrations(cfg, getenv)
	if err != nil {
		return nil, err
	}

	cfg.OIDC = auth.Config{
		IssuerURL:     envOr("UP_OIDC_ISSUER_URL", defaultIssuer),
		ClientID:      envOr("UP_OIDC_CLIENT_ID", defaultClientID),
		RedirectURL:   envOr("UP_OIDC_REDIRECT_URL", defaultRedirect),
		AllowedGroups: splitList(getenv("UP_OIDC_ALLOWED_GROUPS")),
	}

	cfg.ClientAuthentication, err = loadClientAuthentication(getenv, cfg.OIDC)
	if err != nil {
		return nil, err
	}

	return cfg, nil
}

// loadPushConfig reads how up handles the pushes of the GitHub App: the
// secret of its webhooks and whether the clusters they change are rolled
// out.
func loadPushConfig(cfg *config, getenv func(string) string) error {
	if secret := getenv("UP_GITHUB_WEBHOOK_SECRET"); secret != "" {
		cfg.GitHubWebhookSecret = []byte(secret)
	}

	value := getenv("UP_TALOS_ROLLOUT")
	if value == "" {
		return nil
	}

	rollout, err := strconv.ParseBool(value)
	if err != nil {
		return fmt.Errorf("invalid UP_TALOS_ROLLOUT: %w", err)
	}

	cfg.TalosRollout = rollout

	return nil
}

// loadClientAuthentication returns how clients authenticate. With OIDC, they sign in
// like the web interface, so that the server accepts their ID tokens.
func loadClientAuthentication(getenv func(string) string, oidc auth.Config) (discovery.Authentication, error) {
	var clientAuth discovery.Authentication

	switch authType := discovery.AuthenticationType(getenv("UP_CLIENT_AUTH_TYPE")); authType {
	case "", discovery.AuthenticationOIDC:
		clientAuth = discovery.Authentication{
			Type: discovery.AuthenticationOIDC,
			OIDC: &discovery.OIDC{
				Issuer:      oidc.IssuerURL,
				ClientID:    oidc.ClientID,
				Scopes:      oidc.Scopes(),
				RedirectURL: cmp.Or(getenv("UP_CLIENT_OIDC_REDIRECT_URL"), defaultClientRedirect),
			},
		}
	case discovery.AuthenticationExec:
		clientAuth = discovery.Authentication{
			Type: discovery.AuthenticationExec,
			Exec: &discovery.Exec{
				Cmd:  getenv("UP_CLIENT_EXEC_CMD"),
				Args: splitList(getenv("UP_CLIENT_EXEC_ARGS")),
			},
		}
	default:
		clientAuth.Type = authType
	}

	err := clientAuth.Validate()
	if err != nil {
		return discovery.Authentication{}, fmt.Errorf("invalid client authentication: %w", err)
	}

	return clientAuth, nil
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
// case the repository is accessed anonymously. The private key is either set
// directly, such as from a Kubernetes Secret, or read from a file.
func loadGitHubAppConfig(getenv func(string) string) (*gitHubAppConfig, error) {
	appID := getenv("UP_GITHUB_APP_ID")
	installationID := getenv("UP_GITHUB_APP_INSTALLATION_ID")
	key := getenv("UP_GITHUB_APP_PRIVATE_KEY")
	keyFile := getenv("UP_GITHUB_APP_PRIVATE_KEY_FILE")
	hasKey := key != "" || keyFile != ""

	if appID == "" && installationID == "" && !hasKey {
		return nil, nil //nolint:nilnil // A missing GitHub App is valid.
	}

	if appID == "" || installationID == "" || !hasKey {
		return nil, errIncompleteGitHubApp
	}

	cfg := &gitHubAppConfig{APIURL: getenv("UP_GITHUB_API_URL")}

	var err error

	cfg.AppID, cfg.InstallationID, err = parseGitHubAppIDs(appID, installationID)
	if err != nil {
		return nil, err
	}

	cfg.PrivateKey, err = privateKey(key, keyFile)
	if err != nil {
		return nil, err
	}

	return cfg, nil
}

// parseGitHubAppIDs parses the IDs of the GitHub App and its installation.
func parseGitHubAppIDs(appID, installationID string) (int64, int64, error) {
	app, err := strconv.ParseInt(appID, 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid UP_GITHUB_APP_ID: %w", err)
	}

	installation, err := strconv.ParseInt(installationID, 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid UP_GITHUB_APP_INSTALLATION_ID: %w", err)
	}

	return app, installation, nil
}

// privateKey returns the private key of the GitHub App, which is either set
// directly or read from keyFile.
func privateKey(key, keyFile string) ([]byte, error) {
	if key != "" && keyFile != "" {
		return nil, errAmbiguousPrivateKey
	}

	if key != "" {
		return []byte(key), nil
	}

	data, err := os.ReadFile(keyFile) //nolint:gosec // The path is configured by the operator.
	if err != nil {
		return nil, fmt.Errorf("failed to read UP_GITHUB_APP_PRIVATE_KEY_FILE: %w", err)
	}

	return data, nil
}

// loadIntegrations reads the configuration of the optional integrations: the
// GitHub App and the scans of images.
func loadIntegrations(cfg *config, getenv func(string) string) error {
	var err error

	cfg.GitHubApp, err = loadGitHubAppConfig(getenv)
	if err != nil {
		return err
	}

	cfg.Scan, err = loadScanConfig(getenv)

	return err
}

// loadDurations reads how long snapshots are served and how often the
// cleanup policies are applied.
func loadDurations(cfg *config, getenv func(string) string) error {
	var err error

	if value := getenv("UP_GIT_MAX_AGE"); value != "" {
		cfg.GitMaxAge, err = time.ParseDuration(value)
		if err != nil {
			return fmt.Errorf("invalid UP_GIT_MAX_AGE: %w", err)
		}
	}

	cfg.CleanupInterval, err = cleanupInterval(getenv("UP_CLEANUP_INTERVAL"))

	return err
}

// loadScanConfig reads the configuration of the scans of images.
func loadScanConfig(getenv func(string) string) (scanConfig, error) {
	scan := scanConfig{
		Dir:          cmp.Or(getenv("UP_SCAN_DIR"), defaultScanDir),
		Interval:     vulnerability.DefaultInterval,
		MaxImageSize: vulnerability.DefaultMaxImageSize,
	}

	var err error

	if value := getenv("UP_SCAN_ENABLED"); value != "" {
		scan.Enabled, err = strconv.ParseBool(value)
		if err != nil {
			return scanConfig{}, fmt.Errorf("invalid UP_SCAN_ENABLED: %w", err)
		}
	}

	if value := getenv("UP_SCAN_INTERVAL"); value != "" {
		scan.Interval, err = time.ParseDuration(value)
		if err != nil {
			return scanConfig{}, fmt.Errorf("invalid UP_SCAN_INTERVAL: %w", err)
		}
	}

	if value := getenv("UP_SCAN_MAX_IMAGE_SIZE"); value != "" {
		size, err := resource.ParseQuantity(value)
		if err != nil {
			return scanConfig{}, fmt.Errorf("invalid UP_SCAN_MAX_IMAGE_SIZE: %w", err)
		}

		scan.MaxImageSize = size.Value()
	}

	return scan, nil
}

// cleanupInterval parses UP_CLEANUP_INTERVAL, a positive duration such as 24h,
// which defaults to registry.DefaultCleanupInterval.
func cleanupInterval(value string) (time.Duration, error) {
	if value == "" {
		return registry.DefaultCleanupInterval, nil
	}

	interval, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("invalid UP_CLEANUP_INTERVAL: %w", err)
	}

	if interval <= 0 {
		return 0, fmt.Errorf("%w, got %s", errInvalidInterval, value)
	}

	return interval, nil
}
