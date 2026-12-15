package github

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
)

const (
	defaultGitURL = "https://github.com/nicklasfrahm-dev/platform.git"
	defaultBranch = "main"
	// defaultPath is the content of the website in the repository.
	defaultPath   = "cmd/website/content"
	defaultMaxAge = time.Minute
)

var (
	errIncompleteApp = errors.New(
		"WEBSITE_GITHUB_APP_ID, WEBSITE_GITHUB_APP_INSTALLATION_ID and WEBSITE_GITHUB_APP_PRIVATE_KEY or " +
			"WEBSITE_GITHUB_APP_PRIVATE_KEY_FILE must be set together",
	)
	errAmbiguousKey = errors.New(
		"only one of WEBSITE_GITHUB_APP_PRIVATE_KEY and WEBSITE_GITHUB_APP_PRIVATE_KEY_FILE may be set",
	)
)

// Config configures a Store.
type Config struct {
	// GitURL is the URL of the GitHub repository.
	GitURL string
	// Branch is the branch that holds the published content.
	Branch string
	// Path is the content directory in the repository.
	Path string
	// MaxAge is how long a snapshot is served without revalidation.
	MaxAge time.Duration
	// APIURL is the base URL of the GitHub API.
	APIURL string
	// App reads the repository and proposes changes. Without it, the
	// repository is read anonymously and changes cannot be saved.
	App *configuration.GitHubApp
}

// loadConfig reads the configuration via getenv.
func loadConfig(getenv func(string) string) (Config, error) {
	cfg := Config{
		GitURL: cmp.Or(getenv("WEBSITE_GIT_URL"), defaultGitURL),
		Branch: cmp.Or(getenv("WEBSITE_GIT_BRANCH"), defaultBranch),
		Path:   cmp.Or(getenv("WEBSITE_GIT_PATH"), defaultPath),
		MaxAge: defaultMaxAge,
		APIURL: cmp.Or(getenv("WEBSITE_GITHUB_API_URL"), configuration.DefaultGitHubAPIURL),
	}

	if value := getenv("WEBSITE_GIT_MAX_AGE"); value != "" {
		maxAge, err := time.ParseDuration(value)
		if err != nil {
			return Config{}, fmt.Errorf("invalid WEBSITE_GIT_MAX_AGE: %w", err)
		}

		cfg.MaxAge = maxAge
	}

	app, err := loadApp(getenv, cfg.APIURL)
	if err != nil {
		return Config{}, err
	}

	cfg.App = app

	return cfg, nil
}

// loadApp returns nil if no GitHub App is configured. The private key is
// either set directly, such as from a Kubernetes Secret, or read from a file.
func loadApp(getenv func(string) string, apiURL string) (*configuration.GitHubApp, error) {
	appID := getenv("WEBSITE_GITHUB_APP_ID")
	installationID := getenv("WEBSITE_GITHUB_APP_INSTALLATION_ID")
	key := getenv("WEBSITE_GITHUB_APP_PRIVATE_KEY")
	keyFile := getenv("WEBSITE_GITHUB_APP_PRIVATE_KEY_FILE")
	settings := []string{appID, installationID, key + keyFile}

	switch given(settings...) {
	case 0:
		return nil, nil //nolint:nilnil // A missing GitHub App makes the store read-only.
	case len(settings):
	default:
		return nil, errIncompleteApp
	}

	parsedAppID, parsedInstallationID, err := parseAppIDs(appID, installationID)
	if err != nil {
		return nil, err
	}

	pem, err := privateKey(key, keyFile)
	if err != nil {
		return nil, err
	}

	app, err := configuration.NewGitHubApp(parsedAppID, parsedInstallationID, pem, apiURL)
	if err != nil {
		return nil, fmt.Errorf("failed to configure GitHub App: %w", err)
	}

	return app, nil
}

// given counts the values that are set.
func given(values ...string) int {
	count := 0

	for _, value := range values {
		if value != "" {
			count++
		}
	}

	return count
}

// parseAppIDs parses the IDs of the GitHub App and its installation.
func parseAppIDs(appID, installationID string) (int64, int64, error) {
	app, err := strconv.ParseInt(appID, 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid WEBSITE_GITHUB_APP_ID: %w", err)
	}

	installation, err := strconv.ParseInt(installationID, 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid WEBSITE_GITHUB_APP_INSTALLATION_ID: %w", err)
	}

	return app, installation, nil
}

// privateKey returns the private key of the GitHub App, which is either set
// directly or read from keyFile.
func privateKey(key, keyFile string) ([]byte, error) {
	if key != "" && keyFile != "" {
		return nil, errAmbiguousKey
	}

	if key != "" {
		return []byte(key), nil
	}

	data, err := os.ReadFile(keyFile) //nolint:gosec // The path is configured by the operator.
	if err != nil {
		return nil, fmt.Errorf("failed to read WEBSITE_GITHUB_APP_PRIVATE_KEY_FILE: %w", err)
	}

	return data, nil
}
