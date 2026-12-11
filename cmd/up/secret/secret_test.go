package secret

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/clienttest"
	domain "github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
)

const (
	listCmd     = "list"
	getCmd      = "get"
	setCmd      = "set"
	envFlag     = "--env"
	svcFlag     = "--svc"
	secretEnv   = "prd"
	secretSvc   = "up"
	databaseURL = "DATABASE_URL"
	pemValue    = "-----BEGIN KEY-----\nabc\n-----END KEY-----"
)

// mapProvider stores secrets in memory.
type mapProvider struct {
	mu      sync.Mutex
	secrets map[string]string
}

func (*mapProvider) Name() string { return "memory" }

func (p *mapProvider) List(context.Context, domain.Scope) ([]domain.Entry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	entries := make([]domain.Entry, 0, len(p.secrets))
	for key := range p.secrets {
		entries = append(entries, domain.Entry{
			Key: key, Version: 2, UpdatedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		})
	}

	return entries, nil
}

func (p *mapProvider) Get(_ context.Context, _ domain.Scope, key string) (domain.Entry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	value, ok := p.secrets[key]
	if !ok {
		return domain.Entry{}, domain.ErrNotFound
	}

	return domain.Entry{Key: key, Value: value}, nil
}

func (p *mapProvider) Set(_ context.Context, _ domain.Scope, key, value string) (domain.Entry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.secrets[key] = value

	return domain.Entry{Key: key, Value: value, Version: 1}, nil
}

func (p *mapProvider) ListAll(ctx context.Context, _ string) (map[string][]domain.Entry, error) {
	entries, err := p.List(ctx, domain.Scope{})

	return map[string][]domain.Entry{"/platform/" + secretSvc: entries}, err
}

func (p *mapProvider) Delete(_ context.Context, _ domain.Scope, key string) (domain.Entry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if _, ok := p.secrets[key]; !ok {
		return domain.Entry{}, domain.ErrNotFound
	}

	delete(p.secrets, key)

	return domain.Entry{Key: key}, nil
}

// upInstances deploys up to the tenant platform of prd.
type upInstances struct{}

func (upInstances) Instances(_ context.Context, name string) (service.InstanceList, error) {
	if name != secretSvc {
		return service.InstanceList{}, service.ErrNotFound
	}

	return service.InstanceList{Items: []service.Instance{{
		Spec:   service.InstanceSpec{Tenant: "platform"},
		Status: service.InstanceStatus{Environment: secretEnv},
	}}}, nil
}

func (upInstances) AllInstances(context.Context) (service.InstanceList, error) {
	return service.InstanceList{Items: []service.Instance{{
		Spec:   service.InstanceSpec{Tenant: "platform", Service: secretSvc},
		Status: service.InstanceStatus{Environment: secretEnv},
	}}}, nil
}

// newSecretServer serves the secret API to requests with the stored ID
// token.
func newSecretServer(t *testing.T, provider domain.Provider) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	domain.NewRouter(domain.NewService(provider, upInstances{}, slog.New(slog.DiscardHandler))).Register(mux)

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer "+clienttest.IDToken {
			http.Error(writer, "unauthorized", http.StatusUnauthorized)

			return
		}

		mux.ServeHTTP(writer, req)
	}))
	t.Cleanup(server.Close)

	return server
}

// signedIn serves the secret API with provider and returns the path of a
// client configuration that is signed in to it.
func signedIn(t *testing.T, provider domain.Provider) string {
	t.Helper()

	upServer := newSecretServer(t, provider)
	sess, _ := clienttest.NewTestSession(t, clienttest.OIDCServer(upServer.URL, clienttest.IssuerURL))

	creds := client.Credentials{
		Issuer: clienttest.IssuerURL, ClientID: "up", IDToken: clienttest.IDToken,
		Expiry: time.Now().Add(time.Hour),
	}

	err := creds.Save(client.CredentialsPath(sess.ConfigPath, clienttest.ServerName))
	if err != nil {
		t.Fatal(err)
	}

	return sess.ConfigPath
}

// step is a command of TestCommands with its expected outcome.
type step struct {
	name    string
	stdin   string
	args    []string
	wantOut []string
	wantErr string
}

// steps change the same secrets, so they run in order.
func steps() []step {
	return []step{
		{
			name: "empty list", args: []string{listCmd},
			wantOut: []string{"No secrets for up in prd", "up secret set KEY --env prd --svc up"},
		},
		{
			name: "set from stdin", stdin: "postgres://up\n", args: []string{setCmd, databaseURL},
			wantOut: []string{`Set "DATABASE_URL" of up in prd.`, "(version 1)", "pods restart"},
		},
		{
			name: "set several lines", stdin: pemValue + "\n",
			args: []string{setCmd, "PRIVATE_KEY"}, wantOut: []string{`Set "PRIVATE_KEY"`},
		},
		{name: "get", args: []string{getCmd, databaseURL}, wantOut: []string{"postgres://up"}},
		{
			name: "list", args: []string{"ls"},
			wantOut: []string{"KEY", "VERSION", "UPDATED", databaseURL, "PRIVATE_KEY", "2026-12-01T10:00:00Z"},
		},
		{name: "unset", args: []string{"unset", databaseURL}, wantOut: []string{`Unset "DATABASE_URL" of up in prd.`}},
		{name: "get unset", args: []string{getCmd, databaseURL}, wantErr: "secret not found"},
		{name: "invalid key", stdin: "x", args: []string{setCmd, "database-url"}, wantErr: databaseURL},
		{name: "empty value", args: []string{setCmd, "EMPTY"}, wantErr: "Pipe the value to stdin"},
		{name: "not deployed", stdin: "x", args: []string{setCmd, "KEY", envFlag, "stg"}, wantErr: "deploy/clusters"},
		{name: "unknown service", args: []string{listCmd, svcFlag, "nope"}, wantErr: "service not found"},
	}
}

func TestCommands(t *testing.T) {
	t.Parallel()

	provider := &mapProvider{secrets: map[string]string{}}
	scope := []string{envFlag, secretEnv, svcFlag, secretSvc, "--config", signedIn(t, provider)}

	for _, step := range steps() {
		out, err := run(t, step.stdin, append(slices.Clone(scope), step.args...)...)
		if step.wantErr == "" && err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}

		clienttest.AssertError(t, err, step.wantErr)
		clienttest.AssertOutput(t, out, step.wantOut)
	}

	provider.mu.Lock()
	defer provider.mu.Unlock()

	if got := provider.secrets["PRIVATE_KEY"]; got != pemValue {
		t.Fatalf("stored %q, want the lines without the trailing newline", got)
	}
}

func TestRequiresScope(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{
		{listCmd, svcFlag, secretSvc},
		{listCmd, envFlag, secretEnv},
	} {
		_, err := run(t, "", args...)
		if err == nil || !strings.Contains(err.Error(), "required flag") {
			t.Fatalf("%v: got %v, want a required flag error", args, err)
		}
	}
}

func run(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()

	return clienttest.Run(t, RootCommand(), stdin, args...)
}

func TestNotConfigured(t *testing.T) {
	t.Parallel()

	_, err := run(t, "", listCmd, envFlag, secretEnv, svcFlag, secretSvc, "--config",
		signedIn(t, domain.Unconfigured{}))
	clienttest.AssertError(t, err, "Hint: The server has no secret provider")
}
