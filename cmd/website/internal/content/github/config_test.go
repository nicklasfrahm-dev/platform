package github_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"testing"

	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content/github"
)

func TestLoadConfig(t *testing.T) {
	t.Parallel()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("failed to generate key: %v", err)
	}

	privateKey := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	app := map[string]string{
		"WEBSITE_GITHUB_APP_ID":              "1",
		"WEBSITE_GITHUB_APP_INSTALLATION_ID": "2",
		"WEBSITE_GITHUB_APP_PRIVATE_KEY":     privateKey,
	}

	tests := []struct {
		name    string
		env     map[string]string
		wantApp bool
		wantErr bool
	}{
		{name: "without app", env: map[string]string{}},
		{name: "with app", env: app, wantApp: true},
		{name: "incomplete app", env: map[string]string{"WEBSITE_GITHUB_APP_ID": "1"}, wantErr: true},
		{name: "ambiguous key", env: with(app, "WEBSITE_GITHUB_APP_PRIVATE_KEY_FILE", "key.pem"), wantErr: true},
		{name: "invalid app ID", env: with(app, "WEBSITE_GITHUB_APP_ID", "one"), wantErr: true},
		{name: "invalid installation ID", env: with(app, "WEBSITE_GITHUB_APP_INSTALLATION_ID", "two"), wantErr: true},
		{name: "invalid key", env: with(app, "WEBSITE_GITHUB_APP_PRIVATE_KEY", "key"), wantErr: true},
		{name: "invalid max age", env: map[string]string{"WEBSITE_GIT_MAX_AGE": "soon"}, wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			cfg, err := github.LoadConfig(func(key string) string { return test.env[key] })
			if (err != nil) != test.wantErr {
				t.Fatalf("got error %v, want error %t", err, test.wantErr)
			}

			if !test.wantErr && (cfg.App != nil) != test.wantApp {
				t.Fatalf("got app %v, want app %t", cfg.App, test.wantApp)
			}
		})
	}
}

// with returns a copy of env with key set to value.
func with(env map[string]string, key, value string) map[string]string {
	result := map[string]string{key: value}

	for k, v := range env {
		if k != key {
			result[k] = v
		}
	}

	return result
}
