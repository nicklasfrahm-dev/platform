package infisical_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret/infisical"
)

const (
	projectID    = "project-id"
	clientID     = "client-id"
	clientSecret = "client-secret"
	environment  = "prd"
	folder       = "/platform/up"
	key          = "DATABASE_URL"
	updatedAt    = "2026-12-01T10:00:00Z"
	identityID   = "identity-id"
	saToken      = "service-account-token"
)

// fakeInfisical implements the parts of the Infisical API the provider uses.
// Like Infisical, it only stores secrets in existing folders and creates the
// missing parents of new folders.
type fakeInfisical struct {
	mu      sync.Mutex
	folders map[string]bool
	secrets map[string]map[string]fakeSecret
	tokens  map[string]bool
	logins  int
	// omitFolders leaves out the folders of secrets in recursive lists.
	omitFolders bool
}

type fakeSecret struct {
	value   string
	version int
}

func newFakeInfisical() *fakeInfisical {
	return &fakeInfisical{
		folders: map[string]bool{"/": true},
		secrets: map[string]map[string]fakeSecret{},
		tokens:  map[string]bool{},
	}
}

func (f *fakeInfisical) ServeHTTP(writer http.ResponseWriter, req *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if req.Method == http.MethodPost && strings.HasPrefix(req.URL.Path, "/api/v1/auth/") {
		f.login(writer, req)

		return
	}

	params, ok := f.authorize(writer, req)
	if !ok {
		return
	}

	switch {
	case req.URL.Path == "/api/v2/folders" && req.Method == http.MethodPost:
		f.createFolder(writer, params)
	case req.URL.Path == "/api/v4/secrets" && req.Method == http.MethodGet:
		f.list(writer, params)
	case strings.HasPrefix(req.URL.Path, "/api/v4/secrets/"):
		f.secret(writer, req.Method, strings.TrimPrefix(req.URL.Path, "/api/v4/secrets/"), params)
	default:
		fail(writer, http.StatusNotFound, "Route not found")
	}
}

// authorize checks the access token and the project and environment of a
// request and returns its parameters, or responds with an error.
func (f *fakeInfisical) authorize(writer http.ResponseWriter, req *http.Request) (map[string]string, bool) {
	if !f.tokens[strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")] {
		fail(writer, http.StatusUnauthorized, "Invalid token")

		return nil, false
	}

	params := requestParams(req)
	if params["projectId"] != projectID || params["environment"] != environment {
		fail(writer, http.StatusNotFound, "Project or environment not found")

		return nil, false
	}

	return params, true
}

// requestParams merges the query and the JSON body of a request.
func requestParams(req *http.Request) map[string]string {
	params := map[string]string{}

	for name, values := range req.URL.Query() {
		params[name] = values[0]
	}

	var body map[string]any

	_ = json.NewDecoder(req.Body).Decode(&body)

	for name, value := range body {
		params[name], _ = value.(string)
	}

	return params
}

// login accepts the client of Universal Auth and the service account token
// of the identity of JWT Auth.
func (f *fakeInfisical) login(writer http.ResponseWriter, req *http.Request) {
	var body struct {
		ClientID     string `json:"clientId"`
		ClientSecret string `json:"clientSecret"`
		IdentityID   string `json:"identityId"`
		JWT          string `json:"jwt"`
	}

	_ = json.NewDecoder(req.Body).Decode(&body)

	universal := req.URL.Path == "/api/v1/auth/universal-auth/login" &&
		body.ClientID == clientID && body.ClientSecret == clientSecret
	jwt := req.URL.Path == "/api/v1/auth/jwt-auth/login" && body.IdentityID == identityID && body.JWT == saToken

	if !universal && !jwt {
		fail(writer, http.StatusUnauthorized, "Invalid credentials")

		return
	}

	f.logins++
	token := "token-" + strings.Repeat("x", f.logins)
	f.tokens[token] = true

	respond(writer, map[string]any{"accessToken": token, "expiresIn": 7200, "tokenType": "Bearer"})
}

func (f *fakeInfisical) createFolder(writer http.ResponseWriter, params map[string]string) {
	folderPath := path.Join(params["path"], params["name"])
	if f.folders[folderPath] {
		fail(writer, http.StatusBadRequest, "Folder with name '"+params["name"]+"' already exists in path")

		return
	}

	for dir := folderPath; dir != "/"; dir = path.Dir(dir) {
		f.folders[dir] = true
	}

	respond(writer, map[string]any{"folder": map[string]any{"name": params["name"]}})
}

func (f *fakeInfisical) list(writer http.ResponseWriter, params map[string]string) {
	if !f.folders[params["secretPath"]] {
		fail(writer, http.StatusNotFound, "Folder with path '"+params["secretPath"]+"' was not found")

		return
	}

	secrets := []map[string]any{}

	base := strings.TrimSuffix(params["secretPath"], "/") + "/"

	for folderPath, stored := range f.secrets {
		nested := params["recursive"] == "true" && strings.HasPrefix(folderPath, base)
		if folderPath != params["secretPath"] && !nested {
			continue
		}

		for name, secret := range stored {
			value := secret.value
			if params["viewSecretValue"] == "false" {
				value = "<hidden-by-infisical>"
			}

			listed := apiSecret(folderPath, name, value, secret.version)
			if f.omitFolders {
				delete(listed, "secretPath")
			}

			secrets = append(secrets, listed)
		}
	}

	respond(writer, map[string]any{"secrets": secrets})
}

func (f *fakeInfisical) secret(writer http.ResponseWriter, method, name string, params map[string]string) {
	folderPath := params["secretPath"]
	if !f.folders[folderPath] {
		fail(writer, http.StatusNotFound, "Folder with path '"+folderPath+"' not found")

		return
	}

	if f.secrets[folderPath] == nil {
		f.secrets[folderPath] = map[string]fakeSecret{}
	}

	stored, exists := f.secrets[folderPath][name]

	switch {
	case method == http.MethodPost && exists:
		fail(writer, http.StatusBadRequest, "Secret '"+name+"' already exists")

		return
	case method != http.MethodPost && !exists:
		fail(writer, http.StatusNotFound, "Secret with name '"+name+"' not found")

		return
	case method == http.MethodPost || method == http.MethodPatch:
		stored = fakeSecret{value: params["secretValue"], version: stored.version + 1}
		f.secrets[folderPath][name] = stored
	case method == http.MethodDelete:
		delete(f.secrets[folderPath], name)
	}

	respond(writer, map[string]any{"secret": apiSecret(folderPath, name, stored.value, stored.version)})
}

func apiSecret(folderPath, name, value string, version int) map[string]any {
	return map[string]any{
		"id":          folderPath + "/" + name,
		"secretKey":   name,
		"secretValue": value,
		"version":     version,
		"updatedAt":   updatedAt,
		"secretPath":  folderPath,
	}
}

func respond(writer http.ResponseWriter, body map[string]any) {
	writer.Header().Set("Content-Type", "application/json")

	err := json.NewEncoder(writer).Encode(body)
	if err != nil {
		http.Error(writer, err.Error(), http.StatusInternalServerError)
	}
}

func fail(writer http.ResponseWriter, status int, message string) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)

	err := json.NewEncoder(writer).Encode(map[string]string{
		"message": message, "error": http.StatusText(status),
	})
	if err != nil {
		// The status was sent already, which is all the provider needs.
		return
	}
}

// state returns a copy of the stored folders and secrets of the fake.
func (f *fakeInfisical) state() (map[string]bool, map[string]fakeSecret, int) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return maps.Clone(f.folders), maps.Clone(f.secrets[folder]), f.logins
}

func newProvider(t *testing.T) (*infisical.Provider, *fakeInfisical) {
	t.Helper()

	fake := newFakeInfisical()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	return infisical.New(infisical.Config{
		URL:       server.URL,
		ProjectID: projectID,
		Auth:      infisical.UniversalAuth{ClientID: clientID, ClientSecret: clientSecret},
	}, server.Client()), fake
}

func testScope() secret.Scope {
	return secret.Scope{Environment: environment, Path: folder}
}

// mustSet stores a secret or fails the test.
func mustSet(t *testing.T, provider *infisical.Provider, name, value string) secret.Entry {
	t.Helper()

	entry, err := provider.Set(context.Background(), testScope(), name, value)
	if err != nil {
		t.Fatalf("failed to set %s: %v", name, err)
	}

	return entry
}

func TestListAll(t *testing.T) {
	t.Parallel()

	provider, _ := newProvider(t)
	created := mustSet(t, provider, key, "value")

	folders, err := provider.ListAll(context.Background(), environment)
	if err != nil {
		t.Fatalf("failed to list all: %v", err)
	}

	entries := folders[folder]
	if len(folders) != 1 || len(entries) != 1 {
		t.Fatalf("got %+v, want %s in %s", folders, key, folder)
	}

	if got := entries[0]; got.Key != key || got.Value != "" || got.ID != created.ID || got.Version != created.Version {
		t.Fatalf("got %+v, want %s at version %d without its value", got, key, created.Version)
	}
}

func TestListAllRequiresFolders(t *testing.T) {
	t.Parallel()

	provider, fake := newProvider(t)
	mustSet(t, provider, key, "value")

	fake.mu.Lock()
	fake.omitFolders = true
	fake.mu.Unlock()

	_, err := provider.ListAll(context.Background(), environment)
	if !errors.Is(err, secret.ErrProvider) {
		t.Fatalf("got %v, want %v", err, secret.ErrProvider)
	}
}

func TestListMissingFolder(t *testing.T) {
	t.Parallel()

	provider, _ := newProvider(t)

	entries, err := provider.List(context.Background(), testScope())
	if err != nil {
		t.Fatalf("failed to list: %v", err)
	}

	if len(entries) != 0 {
		t.Fatalf("got %d secrets in a missing folder, want none", len(entries))
	}
}

func TestSetCreatesFolder(t *testing.T) {
	t.Parallel()

	provider, fake := newProvider(t)

	created := mustSet(t, provider, key, "postgres://first")
	if created.Key != key || created.Version != 1 {
		t.Fatalf("got %s at version %d, want %s at version 1", created.Key, created.Version, key)
	}

	folders, _, _ := fake.state()
	if !folders["/platform"] || !folders[folder] {
		t.Fatalf("folder %s was not created", folder)
	}

	// The folder exists now, which Infisical rejects to create again.
	mustSet(t, provider, "API_TOKEN", "second")
}

func TestSetUpdates(t *testing.T) {
	t.Parallel()

	provider, _ := newProvider(t)

	mustSet(t, provider, key, "postgres://first")

	updated := mustSet(t, provider, key, "postgres://second")
	if updated.Version != 2 {
		t.Fatalf("got version %d after update, want 2", updated.Version)
	}

	got, err := provider.Get(context.Background(), testScope(), key)
	if err != nil {
		t.Fatalf("failed to get secret: %v", err)
	}

	want := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if got.Value != "postgres://second" || !got.UpdatedAt.Equal(want) {
		t.Fatalf("got %q updated at %s, want the updated value at %s", got.Value, got.UpdatedAt, want)
	}
}

func TestListOmitsValues(t *testing.T) {
	t.Parallel()

	provider, _ := newProvider(t)

	mustSet(t, provider, key, "postgres://up")

	entries, err := provider.List(context.Background(), testScope())
	if err != nil {
		t.Fatalf("failed to list: %v", err)
	}

	if len(entries) != 1 || entries[0].Key != key || entries[0].Value != "" {
		t.Fatalf("got %+v, want only %s without its value", entries, key)
	}
}

func TestGetMissingSecret(t *testing.T) {
	t.Parallel()

	provider, _ := newProvider(t)

	_, err := provider.Get(context.Background(), testScope(), key)
	if !errors.Is(err, secret.ErrNotFound) {
		t.Fatalf("got %v, want %v", err, secret.ErrNotFound)
	}
}

func TestDelete(t *testing.T) {
	t.Parallel()

	provider, fake := newProvider(t)

	mustSet(t, provider, key, "value")

	deleted, err := provider.Delete(context.Background(), testScope(), key)
	if err != nil {
		t.Fatalf("failed to delete secret: %v", err)
	}

	if deleted.Key != key || deleted.Value != "" {
		t.Fatalf("got deleted secret %+v, want %s without its value", deleted, key)
	}

	if _, secrets, _ := fake.state(); len(secrets) != 0 {
		t.Fatalf("secret %s was not deleted", key)
	}

	_, err = provider.Delete(context.Background(), testScope(), key)
	if !errors.Is(err, secret.ErrNotFound) {
		t.Fatalf("got %v deleting a missing secret, want %v", err, secret.ErrNotFound)
	}
}

func TestSignsInAgainAfterRejectedToken(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	provider, fake := newProvider(t)

	_, err := provider.List(ctx, testScope())
	if err != nil {
		t.Fatalf("failed to list: %v", err)
	}

	// Revoke the token, such as when Infisical revoked it.
	fake.mu.Lock()
	clear(fake.tokens)
	fake.mu.Unlock()

	_, err = provider.List(ctx, testScope())
	if err != nil {
		t.Fatalf("failed to list with a revoked token: %v", err)
	}

	if _, _, logins := fake.state(); logins != 2 {
		t.Fatalf("signed in %d times, want 2", logins)
	}
}

func TestRejectedCredentials(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(newFakeInfisical())
	t.Cleanup(server.Close)

	provider := infisical.New(infisical.Config{
		URL: server.URL, ProjectID: projectID, Auth: infisical.UniversalAuth{ClientID: clientID, ClientSecret: "wrong"},
	}, server.Client())

	_, err := provider.List(context.Background(), testScope())
	if !errors.Is(err, secret.ErrProvider) {
		t.Fatalf("got %v, want %v", err, secret.ErrProvider)
	}
}

// configCase is a case of TestConfigFromEnv.
type configCase struct {
	name     string
	env      map[string]string
	wantURL  string
	wantAuth any
	wantErr  bool
}

// configCases returns the cases of TestConfigFromEnv.
func configCases(t *testing.T) []configCase {
	t.Helper()

	tokenFile := filepath.Join(t.TempDir(), "token")
	universal := map[string]string{
		"UP_SECRET_MANAGER_INFISICAL_PROJECT_ID":    projectID,
		"UP_SECRET_MANAGER_INFISICAL_CLIENT_ID":     clientID,
		"UP_SECRET_MANAGER_INFISICAL_CLIENT_SECRET": clientSecret,
	}
	jwt := map[string]string{
		"UP_SECRET_MANAGER_INFISICAL_PROJECT_ID":  projectID,
		"UP_SECRET_MANAGER_INFISICAL_IDENTITY_ID": identityID,
		"UP_SECRET_MANAGER_INFISICAL_TOKEN_FILE":  tokenFile,
	}

	with := func(env map[string]string, key, value string) map[string]string {
		env = maps.Clone(env)
		env[key] = value

		return env
	}

	return []configCase{
		{name: "universal auth", env: universal, wantURL: infisical.DefaultURL, wantAuth: infisical.UniversalAuth{}},
		{name: "jwt auth with projected token", env: jwt, wantURL: infisical.DefaultURL, wantAuth: infisical.JWTAuth{}},
		{
			name: "custom URL", env: with(universal, "UP_SECRET_MANAGER_INFISICAL_URL", "https://app.infisical.com/"),
			wantURL: "https://app.infisical.com", wantAuth: infisical.UniversalAuth{},
		},
		{name: "missing project", env: with(universal, "UP_SECRET_MANAGER_INFISICAL_PROJECT_ID", ""), wantErr: true},
		{name: "missing client secret", env: with(universal, "UP_SECRET_MANAGER_INFISICAL_CLIENT_SECRET", ""), wantErr: true},
		{name: "missing token source", env: with(jwt, "UP_SECRET_MANAGER_INFISICAL_TOKEN_FILE", ""), wantErr: true},
		{name: "ambiguous token source", env: with(jwt, "UP_SECRET_MANAGER_INFISICAL_KUBE_CONTEXT", "dev"), wantErr: true},
		{
			name: "invalid service account",
			env: with(with(with(jwt, "UP_SECRET_MANAGER_INFISICAL_TOKEN_FILE", ""),
				"UP_SECRET_MANAGER_INFISICAL_KUBE_CONTEXT", "dev"), "UP_SECRET_MANAGER_INFISICAL_SERVICE_ACCOUNT", "up"),
			wantErr: true,
		},
		{name: "invalid URL", env: with(universal, "UP_SECRET_MANAGER_INFISICAL_URL", "not a url"), wantErr: true},
	}
}

func TestConfigFromEnv(t *testing.T) {
	t.Parallel()

	tests := configCases(t)

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			cfg, err := infisical.ConfigFromEnv(func(key string) string { return test.env[key] })
			if test.wantErr != (err != nil) {
				t.Fatalf("got error %v, want an error %t", err, test.wantErr)
			}

			if test.wantErr {
				return
			}

			if cfg.URL != test.wantURL || reflect.TypeOf(cfg.Auth) != reflect.TypeOf(test.wantAuth) {
				t.Fatalf("got URL %q and %T, want %q and %T", cfg.URL, cfg.Auth, test.wantURL, test.wantAuth)
			}
		})
	}
}

func TestJWTAuthWithProjectedToken(t *testing.T) {
	t.Parallel()

	fake := newFakeInfisical()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	// The kubelet writes the token with a trailing newline.
	tokenFile := filepath.Join(t.TempDir(), "token")

	err := os.WriteFile(tokenFile, []byte(saToken+"\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	provider := infisical.New(infisical.Config{
		URL:       server.URL,
		ProjectID: projectID,
		Auth:      infisical.JWTAuth{IdentityID: identityID, Tokens: infisical.FileTokenSource{Path: tokenFile}},
	}, server.Client())

	_, err = provider.List(context.Background(), testScope())
	if err != nil {
		t.Fatalf("failed to list with a projected token: %v", err)
	}
}

func TestJWTAuthWithoutToken(t *testing.T) {
	t.Parallel()

	provider := infisical.New(infisical.Config{
		URL:       "http://127.0.0.1:0",
		ProjectID: projectID,
		Auth: infisical.JWTAuth{
			IdentityID: identityID,
			Tokens:     infisical.FileTokenSource{Path: filepath.Join(t.TempDir(), "missing")},
		},
	}, http.DefaultClient)

	_, err := provider.List(context.Background(), testScope())
	if !errors.Is(err, secret.ErrProvider) {
		t.Fatalf("got %v, want %v", err, secret.ErrProvider)
	}
}

func TestKubeTokenSource(t *testing.T) {
	t.Parallel()

	client := fake.NewClientset(&corev1.ServiceAccount{
		Name: "up", Namespace: "platform",
	})

	var requested *authenticationv1.TokenRequest

	client.PrependReactor("create", "serviceaccounts", func(action k8stesting.Action) (bool, runtime.Object, error) {
		create, ok := action.(k8stesting.CreateAction)
		if !ok || action.GetSubresource() != "token" {
			return false, nil, nil
		}

		requested, _ = create.GetObject().(*authenticationv1.TokenRequest)

		return true, &authenticationv1.TokenRequest{Status: authenticationv1.TokenRequestStatus{Token: saToken}}, nil
	})

	source := &infisical.KubeTokenSource{Client: client, Namespace: "platform", Name: "up", Audience: "infisical"}

	token, err := source.Token(context.Background())
	if err != nil {
		t.Fatalf("failed to request token: %v", err)
	}

	if token != saToken || requested == nil || !slices.Equal(requested.Spec.Audiences, []string{"infisical"}) {
		t.Fatalf("got token %q for %+v, want %q for the audience infisical", token, requested, saToken)
	}
}
