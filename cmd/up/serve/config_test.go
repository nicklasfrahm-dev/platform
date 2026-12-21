package serve

import (
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/clienttest"
	"github.com/nicklasfrahm-dev/platform/pkg/auth"
	"github.com/nicklasfrahm-dev/platform/pkg/discovery"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/vulnerability"
)

const (
	envLogLevel     = "UP_LOG_LEVEL"
	envTalosRollout = "UP_TALOS_ROLLOUT"
	envMaxAge       = "UP_GIT_MAX_AGE"
	envCleanup      = "UP_CLEANUP_INTERVAL"
	envAppID        = "UP_GITHUB_APP_ID"
	envPrivateKey   = "UP_GITHUB_APP_PRIVATE_KEY"
	// envInstallationID is the variable of the GitHub App installation.
	envInstallationID = "UP_GITHUB_APP_INSTALLATION_ID"
	// testKey is the private key of the GitHub App in tests.
	testKey        = "key"
	envDatabaseURL = "UP_DATABASE_URL"
	// envClientAuthType selects how clients authenticate.
	envClientAuthType = "UP_CLIENT_AUTH_TYPE"

	testDatabaseURL = "postgres://up@localhost:5432/up"
)

// lookup returns a getenv function backed by env. It sets the required
// UP_DATABASE_URL unless env sets it itself.
func lookup(env map[string]string) func(string) string {
	return func(key string) string {
		if value, ok := env[key]; ok {
			return value
		}

		if key == envDatabaseURL {
			return testDatabaseURL
		}

		return ""
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	t.Parallel()

	cfg, err := loadConfig(lookup(nil))
	if err != nil {
		t.Fatal(err)
	}

	want := config{
		Addr:            defaultAddr,
		LogLevel:        slog.LevelInfo,
		GitURL:          defaultGitURL,
		GitBranch:       defaultBranch,
		GitMaxAge:       defaultMaxAge,
		CleanupInterval: registry.DefaultCleanupInterval,
		EndOfLifeURL:    "https://endoflife.date",
		DatabaseURL:     testDatabaseURL,
		OIDC:            auth.Config{IssuerURL: defaultIssuer, ClientID: defaultClientID, RedirectURL: defaultRedirect},
		ClientAuthentication: discovery.Authentication{
			Type: discovery.AuthenticationOIDC,
			OIDC: &discovery.OIDC{
				Issuer:      defaultIssuer,
				ClientID:    defaultClientID,
				Scopes:      []string{"openid", "profile", "email", "federated:id"},
				RedirectURL: defaultClientRedirect,
			},
		},
		Scan: scanConfig{
			Dir:          defaultScanDir,
			Interval:     vulnerability.DefaultInterval,
			MaxImageSize: vulnerability.DefaultMaxImageSize,
		},
	}
	if !reflect.DeepEqual(*cfg, want) {
		t.Fatalf("got %+v, want %+v", *cfg, want)
	}
}

func TestLoadScanConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		env     map[string]string
		want    scanConfig
		wantErr bool
	}{
		{
			name: "enabled",
			env: map[string]string{
				"UP_SCAN_ENABLED":        "1",
				"UP_SCAN_DIR":            "/var/lib/up",
				"UP_SCAN_INTERVAL":       "1h",
				"UP_SCAN_MAX_IMAGE_SIZE": "1Gi",
			},
			want: scanConfig{Enabled: true, Dir: "/var/lib/up", Interval: time.Hour, MaxImageSize: 1 << 30},
		},
		{name: "invalid size", env: map[string]string{"UP_SCAN_MAX_IMAGE_SIZE": "large"}, wantErr: true},
		{name: "invalid flag", env: map[string]string{"UP_SCAN_ENABLED": "maybe"}, wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := loadScanConfig(lookup(test.env))
			if (err != nil) != test.wantErr {
				t.Fatalf("loadScanConfig() error = %v, want error %t", err, test.wantErr)
			}

			if !test.wantErr && got != test.want {
				t.Errorf("loadScanConfig() = %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestLoadConfigOverrides(t *testing.T) {
	t.Parallel()

	cfg, err := loadConfig(lookup(map[string]string{
		envLogLevel: "debug", envMaxAge: "5m", "UP_GIT_BRANCH": "dev", envCleanup: "6h",
	}))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.LogLevel != slog.LevelDebug || cfg.GitMaxAge != 5*time.Minute || cfg.GitBranch != "dev" ||
		cfg.CleanupInterval != 6*time.Hour {
		t.Fatalf("unexpected overrides: %+v", cfg)
	}
}

func TestLoadConfigWebhookSecret(t *testing.T) {
	t.Parallel()

	cfg, err := loadConfig(lookup(map[string]string{"UP_GITHUB_WEBHOOK_SECRET": "secret"}))
	if err != nil {
		t.Fatal(err)
	}

	if string(cfg.GitHubWebhookSecret) != "secret" {
		t.Fatalf("got secret %q, want %q", cfg.GitHubWebhookSecret, "secret")
	}
}

func TestLoadConfigTalosRollout(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		env  map[string]string
		want bool
	}{
		{name: "default", env: nil},
		{name: "without webhooks", env: map[string]string{envTalosRollout: "true"}},
		{name: "with webhooks", env: map[string]string{
			envTalosRollout: "true", "UP_GITHUB_WEBHOOK_SECRET": "webhook",
		}, want: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			cfg, err := loadConfig(lookup(test.env))
			if err != nil {
				t.Fatal(err)
			}

			if rolloutEnabled(cfg) != test.want {
				t.Fatalf("rolloutEnabled() = %t, want %t", rolloutEnabled(cfg), test.want)
			}
		})
	}
}

func TestLoadConfigOIDC(t *testing.T) {
	t.Parallel()

	cfg, err := loadConfig(lookup(map[string]string{
		"UP_OIDC_ISSUER_URL":     clienttest.IssuerURL,
		"UP_OIDC_ALLOWED_GROUPS": "org:platform, ,org:admins",
	}))
	if err != nil {
		t.Fatal(err)
	}

	oidc := cfg.OIDC
	if oidc.IssuerURL != clienttest.IssuerURL || oidc.ClientID != defaultClientID ||
		oidc.RedirectURL != defaultRedirect || !slices.Equal(oidc.AllowedGroups, []string{"org:platform", "org:admins"}) {
		t.Fatalf("unexpected OIDC configuration: %+v", oidc)
	}
}

func TestLoadConfigGitHubApp(t *testing.T) {
	t.Parallel()

	keyFile := filepath.Join(t.TempDir(), "key.pem")

	err := os.WriteFile(keyFile, []byte(testKey), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	cfg, err := loadConfig(lookup(map[string]string{
		envAppID:                         "1",
		envInstallationID:                "2",
		"UP_GITHUB_APP_PRIVATE_KEY_FILE": keyFile,
	}))
	if err != nil {
		t.Fatal(err)
	}

	app := cfg.GitHubApp
	if app == nil || app.AppID != 1 || app.InstallationID != 2 || string(app.PrivateKey) != testKey {
		t.Fatalf("unexpected GitHub App: %+v", app)
	}
}

func TestLoadConfigGitHubAppKey(t *testing.T) {
	t.Parallel()

	cfg, err := loadConfig(lookup(map[string]string{
		envAppID:          "1",
		envInstallationID: "2",
		envPrivateKey:     testKey,
	}))
	if err != nil {
		t.Fatal(err)
	}

	if app := cfg.GitHubApp; app == nil || string(app.PrivateKey) != testKey {
		t.Fatalf("unexpected GitHub App: %+v", app)
	}
}

func TestLoadConfigErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		env  map[string]string
	}{
		{name: "invalid log level", env: map[string]string{envLogLevel: "loud"}},
		{name: "invalid max age", env: map[string]string{envMaxAge: "soon"}},
		{name: "invalid cleanup interval", env: map[string]string{envCleanup: "daily"}},
		{name: "negative cleanup interval", env: map[string]string{envCleanup: "-1h"}},
		{name: "invalid talos rollout", env: map[string]string{envTalosRollout: "sometimes"}},
		{name: "incomplete github app", env: map[string]string{envAppID: "1"}},
		{name: "github app without key", env: map[string]string{
			envAppID: "1", envInstallationID: "2",
		}},
		{name: "ambiguous github app key", env: map[string]string{
			envAppID: "1", envInstallationID: "2",
			envPrivateKey: testKey, "UP_GITHUB_APP_PRIVATE_KEY_FILE": "/key.pem",
		}},
		{name: "missing database url", env: map[string]string{envDatabaseURL: ""}},
		{name: "unknown client auth type", env: map[string]string{envClientAuthType: "Basic"}},
		{name: "client redirect on all interfaces", env: map[string]string{
			"UP_CLIENT_OIDC_REDIRECT_URL": "http://0.0.0.0:18080/",
		}},
		{name: "client auth command missing", env: map[string]string{
			envClientAuthType: string(discovery.AuthenticationExec),
		}},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			_, err := loadConfig(lookup(testCase.env))
			if err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestLoadClientAuthentication(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		env  map[string]string
		want discovery.Authentication
	}{
		{
			name: "OIDC of the server with groups",
			env: map[string]string{
				envClientAuthType:             string(discovery.AuthenticationOIDC),
				"UP_OIDC_CLIENT_ID":           "cli",
				"UP_OIDC_ALLOWED_GROUPS":      "org:team",
				"UP_CLIENT_OIDC_REDIRECT_URL": "http://localhost:0/",
			},
			want: discovery.Authentication{Type: discovery.AuthenticationOIDC, OIDC: &discovery.OIDC{
				Issuer:      defaultIssuer,
				ClientID:    "cli",
				Scopes:      []string{"openid", "profile", "email", "federated:id", "groups"},
				RedirectURL: "http://localhost:0/",
			}},
		},
		{
			name: "command",
			env: map[string]string{
				envClientAuthType:     string(discovery.AuthenticationExec),
				"UP_CLIENT_EXEC_CMD":  "gcloud",
				"UP_CLIENT_EXEC_ARGS": "auth, print-identity-token",
			},
			want: discovery.Authentication{Type: discovery.AuthenticationExec, Exec: &discovery.Exec{
				Cmd:  "gcloud",
				Args: []string{"auth", "print-identity-token"},
			}},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			cfg, err := loadConfig(lookup(test.env))
			if err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(cfg.ClientAuthentication, test.want) {
				t.Fatalf("got %+v, want %+v", cfg.ClientAuthentication, test.want)
			}
		})
	}
}
