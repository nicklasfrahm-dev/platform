package main

import (
	"log/slog"
	"reflect"
	"testing"

	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content"
	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content/dir"
	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/web"
	"github.com/nicklasfrahm-dev/platform/pkg/auth"
)

func TestLoadConfig(t *testing.T) {
	t.Parallel()

	defaults := config{
		Addr:     defaultAddr,
		LogLevel: slog.LevelInfo,
		URL:      defaultURL,
		Store:    dir.Name,
		OIDC: auth.Config{
			IssuerURL:    defaultIssuer,
			ClientID:     defaultClientID,
			RedirectURL:  defaultRedirect,
			Paths:        web.Paths,
			CookiePrefix: web.CookiePrefix,
		},
	}

	overrides := defaults
	overrides.Addr = "127.0.0.1:9000"
	overrides.URL = "https://example.com"
	overrides.Store = "github"
	overrides.LogLevel = slog.LevelDebug
	overrides.OIDC.AllowedGroups = []string{"org:team", "org:admins"}

	tests := []struct {
		name    string
		env     map[string]string
		want    *config
		wantErr bool
	}{
		{name: "defaults", want: &defaults},
		{
			name: "overrides",
			env: map[string]string{
				"WEBSITE_ADDR":                "127.0.0.1:9000",
				"WEBSITE_URL":                 "https://example.com",
				"WEBSITE_CONTENT_STORE":       "github",
				"WEBSITE_LOG_LEVEL":           "debug",
				"WEBSITE_OIDC_ALLOWED_GROUPS": "org:team, ,org:admins",
			},
			want: &overrides,
		},
		{name: "invalid log level", env: map[string]string{"WEBSITE_LOG_LEVEL": "loud"}, wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := loadConfig(func(key string) string { return test.env[key] })
			if (err != nil) != test.wantErr {
				t.Fatalf("got error %v, want error %t", err, test.wantErr)
			}

			if !test.wantErr && !reflect.DeepEqual(got, test.want) {
				t.Fatalf("got %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestStoresAreRegistered(t *testing.T) {
	t.Parallel()

	_, err := stores.New("unknown", func(string) string { return "" }, slog.New(slog.DiscardHandler))
	if err == nil {
		t.Fatal("created an unknown store")
	}

	store, err := stores.New(dir.Name, func(key string) string {
		return map[string]string{"WEBSITE_CONTENT_DIR": "content"}[key]
	}, slog.New(slog.DiscardHandler))
	if err != nil || store.Name() != dir.Name {
		t.Fatalf("got store %v and error %v", store, err)
	}
}

// TestContentIsValid checks the content of the website in the repository, so
// that changes that break it fail before they are published.
func TestContentIsValid(t *testing.T) {
	t.Parallel()

	store, err := dir.New("content")
	if err != nil {
		t.Fatalf("failed to open content: %v", err)
	}

	site, err := content.NewService(store, slog.New(slog.DiscardHandler)).Site(t.Context())
	if err != nil {
		t.Fatalf("failed to load content: %v", err)
	}

	for _, problem := range site.Problems {
		t.Errorf("%s: %s", problem.File, problem.Message)
	}

	if site.Home.Name == "" {
		t.Error("home page has no name")
	}
}
