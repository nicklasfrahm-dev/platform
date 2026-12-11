package secret_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cloudevents/sdk-go/v2/event"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
)

const (
	upName       = "up"
	prd          = "prd"
	dbKey        = "DATABASE_URL"
	dbURL        = "postgres://up"
	upPath       = "/platform/up"
	providerName = "memory"
)

// errOf returns the error of a call, discarding its result.
func errOf[T any](_ T, err error) error {
	return err
}

// memoryProvider stores secrets in memory. Like Infisical, it assigns every
// secret an ID and counts its versions.
type memoryProvider struct {
	mu      sync.Mutex
	secrets map[secret.Scope]map[string]secret.Entry
	created int
}

func newMemoryProvider() *memoryProvider {
	return &memoryProvider{secrets: map[secret.Scope]map[string]secret.Entry{}}
}

func (*memoryProvider) Name() string { return providerName }

func (p *memoryProvider) List(_ context.Context, scope secret.Scope) ([]secret.Entry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	entries := make([]secret.Entry, 0, len(p.secrets[scope]))
	for _, entry := range p.secrets[scope] {
		entries = append(entries, entry)
	}

	return entries, nil
}

func (p *memoryProvider) ListAll(_ context.Context, environment string) (map[string][]secret.Entry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	folders := map[string][]secret.Entry{}

	for scope, entries := range p.secrets {
		if scope.Environment != environment {
			continue
		}

		for _, entry := range entries {
			entry.Value = ""
			folders[scope.Path] = append(folders[scope.Path], entry)
		}
	}

	return folders, nil
}

func (p *memoryProvider) Get(_ context.Context, scope secret.Scope, key string) (secret.Entry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	entry, ok := p.secrets[scope][key]
	if !ok {
		return secret.Entry{}, secret.ErrNotFound
	}

	return entry, nil
}

func (p *memoryProvider) Set(_ context.Context, scope secret.Scope, key, value string) (secret.Entry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.secrets[scope] == nil {
		p.secrets[scope] = map[string]secret.Entry{}
	}

	entry, ok := p.secrets[scope][key]
	if !ok {
		p.created++
		entry = secret.Entry{ID: "secret-" + strconv.Itoa(p.created), Key: key}
	}

	entry.Value = value
	entry.Version++
	p.secrets[scope][key] = entry

	return entry, nil
}

func (p *memoryProvider) Delete(_ context.Context, scope secret.Scope, key string) (secret.Entry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	entry, ok := p.secrets[scope][key]
	if !ok {
		return secret.Entry{}, secret.ErrNotFound
	}

	delete(p.secrets[scope], key)

	entry.Value = ""

	return entry, nil
}

// staticInstances serves fixed instances per service.
type staticInstances map[string][]service.Instance

func (s staticInstances) Instances(_ context.Context, name string) (service.InstanceList, error) {
	instances, ok := s[name]
	if !ok {
		return service.InstanceList{}, service.ErrNotFound
	}

	return service.InstanceList{Items: instances}, nil
}

func (s staticInstances) AllInstances(context.Context) (service.InstanceList, error) {
	var all []service.Instance

	for name, instances := range s {
		for _, instance := range instances {
			instance.Spec.Service = name
			all = append(all, instance)
		}
	}

	return service.InstanceList{Items: all}, nil
}

func instance(tenant, environment string) service.Instance {
	return service.Instance{
		Spec:   service.InstanceSpec{Tenant: tenant},
		Status: service.InstanceStatus{Environment: environment},
	}
}

// recordingPublisher records published events.
type recordingPublisher struct {
	mu     sync.Mutex
	events []event.Event
}

func (p *recordingPublisher) Publish(_ context.Context, events ...event.Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.events = append(p.events, events...)

	return nil
}

func newTestService(provider secret.Provider, publisher *recordingPublisher) *secret.Service {
	instances := staticInstances{
		upName:  {instance("platform", prd), instance("platform", "stg")},
		"split": {instance("a", prd), instance("b", prd)},
	}

	return secret.NewService(provider, instances, slog.New(slog.DiscardHandler), secret.WithPublisher(publisher))
}

func TestValidateKey(t *testing.T) {
	t.Parallel()

	tests := []struct {
		key   string
		valid bool
	}{
		{"DATABASE_URL", true},
		{"S3_BUCKET", true},
		{"A", true},
		{"database_url", false},
		{"Database_Url", false},
		{"1PASSWORD", false},
		{"_LEADING", false},
		{"WITH-DASH", false},
		{"WITH SPACE", false},
		{"", false},
		{strings.Repeat("A", secret.MaxKeyLength+1), false},
	}

	for _, test := range tests {
		t.Run(test.key, func(t *testing.T) {
			t.Parallel()

			err := secret.ValidateKey(test.key)
			if test.valid != (err == nil) {
				t.Fatalf("got error %v, want valid %t", err, test.valid)
			}

			if err != nil && !errors.Is(err, secret.ErrInvalid) {
				t.Fatalf("got %v, want %v", err, secret.ErrInvalid)
			}
		})
	}
}

func TestSetStoresInTenantFolder(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	provider := newMemoryProvider()
	publisher := &recordingPublisher{}
	secrets := newTestService(provider, publisher)

	changes, unsubscribe := secrets.Subscribe()
	defer unsubscribe()

	stored, err := secrets.Set(ctx, upName, prd, dbKey, dbURL)
	if err != nil {
		t.Fatalf("failed to set secret: %v", err)
	}

	if stored.Spec.Value != "" {
		t.Fatal("set returned the value of the secret")
	}

	if stored.Status.Tenant != "platform" || stored.Status.Path != upPath || stored.Status.Provider != providerName {
		t.Fatalf("got status %+v, want tenant platform at %s", stored.Status, upPath)
	}

	if value := provider.secrets[secret.Scope{Environment: prd, Path: upPath}][dbKey].Value; value != dbURL {
		t.Fatalf("provider stored %q, want %q", value, dbURL)
	}

	assertNotified(t, changes, publisher)
}

// assertNotified checks that a change of a secret was announced to the
// subscribers and published without the value of the secret.
func assertNotified(t *testing.T, changes <-chan struct{}, publisher *recordingPublisher) {
	t.Helper()

	select {
	case <-changes:
	default:
		t.Fatal("subscribers were not notified")
	}

	if len(publisher.events) != 1 || publisher.events[0].Type() != secret.EventSet {
		t.Fatalf("got events %v, want one %s", publisher.events, secret.EventSet)
	}

	if strings.Contains(string(publisher.events[0].Data()), dbURL) {
		t.Fatal("event carries the value of the secret")
	}
}

func TestListOmitsValues(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	secrets := newTestService(newMemoryProvider(), &recordingPublisher{})

	for _, key := range []string{"ZETA", "ALPHA"} {
		_, err := secrets.Set(ctx, upName, prd, key, "value")
		if err != nil {
			t.Fatalf("failed to set %s: %v", key, err)
		}
	}

	list, err := secrets.List(ctx, upName, prd)
	if err != nil {
		t.Fatalf("failed to list: %v", err)
	}

	if len(list.Items) != 2 || list.Items[0].Metadata.Name != "ALPHA" || list.Items[1].Metadata.Name != "ZETA" {
		t.Fatalf("got %+v, want ALPHA and ZETA sorted", list.Items)
	}

	for _, item := range list.Items {
		if item.Spec.Value != "" {
			t.Fatalf("list returned the value of %s", item.Metadata.Name)
		}
	}
}

func TestGetReturnsValue(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	secrets := newTestService(newMemoryProvider(), &recordingPublisher{})

	_, err := secrets.Set(ctx, upName, prd, dbKey, dbURL)
	if err != nil {
		t.Fatalf("failed to set: %v", err)
	}

	got, err := secrets.Get(ctx, upName, prd, dbKey)
	if err != nil {
		t.Fatalf("failed to get: %v", err)
	}

	if got.Spec.Value != dbURL {
		t.Fatalf("got value %q, want %q", got.Spec.Value, dbURL)
	}
}

func TestErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	secrets := newTestService(newMemoryProvider(), &recordingPublisher{})
	unconfigured := newTestService(secret.Unconfigured{}, &recordingPublisher{})

	tests := []struct {
		name string
		call func() error
		want error
	}{
		{"invalid key", func() error { return errOf(secrets.Set(ctx, upName, prd, "lower", "value")) }, secret.ErrInvalid},
		{"value too large", func() error {
			return errOf(secrets.Set(ctx, upName, prd, dbKey, strings.Repeat("x", secret.MaxValueSize+1)))
		}, secret.ErrInvalid},
		{"unknown service", func() error { return errOf(secrets.List(ctx, "unknown", prd)) }, service.ErrNotFound},
		{"not deployed", func() error { return errOf(secrets.List(ctx, upName, "dev")) }, secret.ErrNotDeployed},
		{"several tenants", func() error { return errOf(secrets.List(ctx, "split", prd)) }, secret.ErrAmbiguous},
		{"missing secret", func() error { return errOf(secrets.Get(ctx, upName, prd, "MISSING")) }, secret.ErrNotFound},
		{"not configured", func() error { return errOf(unconfigured.List(ctx, upName, prd)) }, secret.ErrNotConfigured},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			err := test.call()
			if !errors.Is(err, test.want) {
				t.Fatalf("got %v, want %v", err, test.want)
			}
		})
	}
}

func TestRegistry(t *testing.T) {
	t.Parallel()

	registry := secret.Registry{providerName: func(func(string) string) (secret.Provider, error) {
		return newMemoryProvider(), nil
	}}

	provider, err := registry.New("", nil)
	if err != nil || provider.Name() != "" {
		t.Fatalf("got %v, %v without a name, want the unconfigured provider", provider, err)
	}

	provider, err = registry.New(providerName, nil)
	if err != nil || provider.Name() != providerName {
		t.Fatalf("got %v, %v, want the memory provider", provider, err)
	}

	_, err = registry.New("vault", nil)
	if !errors.Is(err, secret.ErrUnknownProvider) {
		t.Fatalf("got %v, want %v", err, secret.ErrUnknownProvider)
	}
}

func TestRouter(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	secret.NewRouter(newTestService(newMemoryProvider(), &recordingPublisher{})).Register(mux)

	base := "/api/v1/services/up/environments/prd/secrets"

	tests := []struct {
		method, path, body string
		want               int
	}{
		{http.MethodPut, base + "/" + dbKey, `{"value":"` + dbURL + `"}`, http.StatusOK},
		{http.MethodGet, base, "", http.StatusOK},
		{http.MethodGet, base + "/" + dbKey, "", http.StatusOK},
		{http.MethodPut, base + "/lower", `{"value":"x"}`, http.StatusBadRequest},
		{http.MethodPut, base + "/" + dbKey, `not json`, http.StatusBadRequest},
		{http.MethodGet, "/api/v1/services/up/environments/dev/secrets", "", http.StatusNotFound},
		{http.MethodGet, "/api/v1/services/split/environments/prd/secrets", "", http.StatusConflict},
		{http.MethodDelete, base + "/" + dbKey, "", http.StatusNoContent},
		{http.MethodDelete, base + "/" + dbKey, "", http.StatusNotFound},
	}

	// The cases change the same secret, so they run in order.
	for _, test := range tests {
		req := httptest.NewRequestWithContext(t.Context(), test.method, test.path, strings.NewReader(test.body))
		req.Header.Set("Content-Type", "application/json")

		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, req)

		if recorder.Code != test.want {
			body, _ := io.ReadAll(recorder.Body)
			t.Fatalf("%s %s: got %d (%s), want %d", test.method, test.path, recorder.Code, body, test.want)
		}

		if test.method == http.MethodGet && test.path == base {
			var list secret.SecretList

			err := json.NewDecoder(recorder.Body).Decode(&list)
			if err != nil || len(list.Items) != 1 || list.Items[0].Spec.Value != "" {
				t.Fatalf("got list %+v (%v), want one secret without its value", list, err)
			}
		}
	}
}
