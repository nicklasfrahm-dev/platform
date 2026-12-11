// Package infisical implements a secret provider backed by the Infisical API.
// It authenticates as a machine identity, preferably with a Kubernetes service
// account token and JWT Auth, and stores the secrets of a scope in the folder
// of the environment of one project.
package infisical

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
	"github.com/nicklasfrahm-dev/platform/pkg/telemetry"
)

const (
	// Name is the name of the provider in the secret.Registry.
	Name = "infisical"
	// DefaultURL is the base URL of Infisical Cloud in the EU.
	DefaultURL = "https://eu.infisical.com"
	// DefaultTimeout bounds every request to the Infisical API.
	DefaultTimeout = 15 * time.Second

	// tokenLeeway renews access tokens before they expire.
	tokenLeeway = time.Minute
	// maxResponseSize bounds the responses of the Infisical API.
	maxResponseSize = 8 << 20
	// secretType selects shared secrets instead of personal overrides.
	secretType = "shared"

	// envPrefix is the prefix of the environment variables of the provider.
	envPrefix = "UP_SECRET_MANAGER_INFISICAL_"

	// fieldProject and fieldEnvironment select the project and environment
	// in queries and bodies.
	fieldProject     = "projectId"
	fieldEnvironment = "environment"
)

var (
	errMissingProject     = errors.New(envPrefix + "PROJECT_ID must be set")
	errMissingCredentials = errors.New(envPrefix + "IDENTITY_ID or " + envPrefix + "CLIENT_ID and " +
		envPrefix + "CLIENT_SECRET must be set")
	errMissingTokenSource = errors.New(envPrefix + "IDENTITY_ID requires " + envPrefix + "TOKEN_FILE or " +
		envPrefix + "KUBE_CONTEXT")
	errAmbiguousTokenSource = errors.New("only one of " + envPrefix + "TOKEN_FILE and " + envPrefix +
		"KUBE_CONTEXT may be set")
	errApproval = errors.New("the change requires an approval in Infisical")
	errNoFolder = errors.New("the recursive list of Infisical lacks the folder of a secret")
)

// Config configures the Infisical provider.
type Config struct {
	// URL is the base URL of Infisical, such as https://app.infisical.com.
	URL string
	// ProjectID is the ID of the project that holds the secrets.
	ProjectID string
	// Auth signs in to Infisical as the machine identity of up.
	Auth Authenticator
}

// ConfigFromEnv reads the configuration from UP_SECRET_MANAGER_INFISICAL_* variables via
// getenv. With UP_SECRET_MANAGER_INFISICAL_IDENTITY_ID, up signs in with JWT Auth and a
// service account token, which is read from UP_SECRET_MANAGER_INFISICAL_TOKEN_FILE, such as
// a projected token in a pod, or requested with the context
// UP_SECRET_MANAGER_INFISICAL_KUBE_CONTEXT of a kubeconfig for local development. Otherwise,
// up signs in with Universal Auth and UP_SECRET_MANAGER_INFISICAL_CLIENT_ID and
// UP_SECRET_MANAGER_INFISICAL_CLIENT_SECRET.
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	cfg := Config{
		URL:       strings.TrimSuffix(getenv(envPrefix+"URL"), "/"),
		ProjectID: getenv(envPrefix+"PROJECT_ID"),
	}

	if cfg.URL == "" {
		cfg.URL = DefaultURL
	}

	_, err := url.ParseRequestURI(cfg.URL)
	if err != nil {
		return Config{}, fmt.Errorf("invalid UP_SECRET_MANAGER_INFISICAL_URL: %w", err)
	}

	if cfg.ProjectID == "" {
		return Config{}, errMissingProject
	}

	cfg.Auth, err = authFromEnv(getenv)
	if err != nil {
		return Config{}, err
	}

	return cfg, nil
}

// authFromEnv returns how up signs in to Infisical.
//
//nolint:ireturn // Authenticators are pluggable.
func authFromEnv(getenv func(string) string) (Authenticator, error) {
	identityID := getenv(envPrefix+"IDENTITY_ID")
	if identityID == "" {
		auth := UniversalAuth{
			ClientID:     getenv(envPrefix+"CLIENT_ID"),
			ClientSecret: getenv(envPrefix+"CLIENT_SECRET"),
		}

		if auth.ClientID == "" || auth.ClientSecret == "" {
			return nil, errMissingCredentials
		}

		return auth, nil
	}

	tokenFile, kubeContext := getenv(envPrefix+"TOKEN_FILE"), getenv(envPrefix+"KUBE_CONTEXT")

	switch {
	case tokenFile != "" && kubeContext != "":
		return nil, errAmbiguousTokenSource
	case tokenFile != "":
		return JWTAuth{IdentityID: identityID, Tokens: FileTokenSource{Path: tokenFile}}, nil
	case kubeContext != "":
		tokens, err := NewKubeTokenSource(getenv(envPrefix+"KUBECONFIG"), kubeContext,
			envOr(getenv, envPrefix+"SERVICE_ACCOUNT", DefaultServiceAccount),
			envOr(getenv, envPrefix+"AUDIENCE", DefaultAudience))
		if err != nil {
			return nil, err
		}

		return JWTAuth{IdentityID: identityID, Tokens: tokens}, nil
	default:
		return nil, errMissingTokenSource
	}
}

func envOr(getenv func(string) string, key, fallback string) string {
	if value := getenv(key); value != "" {
		return value
	}

	return fallback
}

// Factory creates the provider from the environment. It is registered as
// Name in a secret.Registry.
//
//nolint:ireturn // Implements secret.Factory.
func Factory(getenv func(string) string) (secret.Provider, error) {
	cfg, err := ConfigFromEnv(getenv)
	if err != nil {
		return nil, err
	}

	return New(cfg, telemetry.NewHTTPClient(DefaultTimeout)), nil
}

// Provider stores secrets in Infisical.
type Provider struct {
	cfg    Config
	client *http.Client
	now    func() time.Time

	mu      sync.Mutex
	token   string
	expires time.Time
}

var _ secret.Provider = (*Provider)(nil)

// New creates a provider that calls the Infisical API with client.
func New(cfg Config, client *http.Client) *Provider {
	return &Provider{cfg: cfg, client: client, now: time.Now}
}

// Name implements secret.Provider.
func (p *Provider) Name() string {
	return Name
}

// apiSecret is a secret as returned by the Infisical API.
type apiSecret struct {
	ID          string    `json:"id"`
	SecretKey   string    `json:"secretKey"`
	SecretValue string    `json:"secretValue"`
	Version     int       `json:"version"`
	UpdatedAt   time.Time `json:"updatedAt"`
	// SecretPath is the folder of the secret, which recursive lists set.
	SecretPath string `json:"secretPath"`
}

func (s apiSecret) entry() secret.Entry {
	return secret.Entry{ID: s.ID, Key: s.SecretKey, Value: s.SecretValue, Version: s.Version, UpdatedAt: s.UpdatedAt}
}

// mutation is the response of a change, which is either applied or awaits an
// approval.
type mutation struct {
	Secret *apiSecret `json:"secret"`
}

// List implements secret.Provider. A missing folder has no secrets.
func (p *Provider) List(ctx context.Context, scope secret.Scope) ([]secret.Entry, error) {
	query := p.query(scope)
	query.Set("viewSecretValue", "false")
	query.Set("recursive", "false")

	var resp struct {
		Secrets []apiSecret `json:"secrets"`
	}

	err := p.do(ctx, http.MethodGet, "/api/v4/secrets?"+query.Encode(), nil, &resp)
	if err != nil {
		if isStatus(err, http.StatusNotFound) {
			return []secret.Entry{}, nil
		}

		return nil, err
	}

	entries := make([]secret.Entry, 0, len(resp.Secrets))
	for _, s := range resp.Secrets {
		entry := s.entry()
		entry.Value = ""
		entries = append(entries, entry)
	}

	return entries, nil
}

// ListAll implements secret.Provider. It lists the folders of the
// environment recursively with a single request.
func (p *Provider) ListAll(ctx context.Context, environment string) (map[string][]secret.Entry, error) {
	query := p.query(secret.Scope{Environment: environment, Path: "/"})
	query.Set("viewSecretValue", "false")
	query.Set("recursive", "true")

	var resp struct {
		Secrets []apiSecret `json:"secrets"`
	}

	err := p.do(ctx, http.MethodGet, "/api/v4/secrets?"+query.Encode(), nil, &resp)
	if err != nil {
		if isStatus(err, http.StatusNotFound) {
			return map[string][]secret.Entry{}, nil
		}

		return nil, err
	}

	folders := make(map[string][]secret.Entry)

	for _, listed := range resp.Secrets {
		// Secrets cannot be attributed to a service without their folder.
		if listed.SecretPath == "" {
			return nil, fmt.Errorf("%w: %w: %s", secret.ErrProvider, errNoFolder, listed.SecretKey)
		}

		entry := listed.entry()
		entry.Value = ""
		folder := path.Clean("/" + listed.SecretPath)
		folders[folder] = append(folders[folder], entry)
	}

	return folders, nil
}

// Get implements secret.Provider. The value is returned as stored, without
// expanding references to other secrets.
func (p *Provider) Get(ctx context.Context, scope secret.Scope, key string) (secret.Entry, error) {
	query := p.query(scope)
	query.Set("viewSecretValue", "true")
	query.Set("type", secretType)

	var resp struct {
		Secret apiSecret `json:"secret"`
	}

	err := p.do(ctx, http.MethodGet, secretPath(key)+"?"+query.Encode(), nil, &resp)
	if err != nil {
		return secret.Entry{}, notFound(err, key)
	}

	return resp.Secret.entry(), nil
}

// Set implements secret.Provider. Infisical creates and updates secrets with
// different requests and only creates secrets in existing folders, so Set
// updates the secret and otherwise creates its folder and the secret.
func (p *Provider) Set(ctx context.Context, scope secret.Scope, key, value string) (secret.Entry, error) {
	body := p.body(scope)
	body["secretValue"] = value

	var resp mutation

	err := p.do(ctx, http.MethodPatch, secretPath(key), body, &resp)
	if isStatus(err, http.StatusNotFound) {
		err = p.ensureFolder(ctx, scope)
		if err != nil {
			return secret.Entry{}, err
		}

		err = p.do(ctx, http.MethodPost, secretPath(key), body, &resp)
	}

	if err != nil {
		return secret.Entry{}, err
	}

	if resp.Secret == nil {
		return secret.Entry{}, fmt.Errorf("%w: %w", secret.ErrProvider, errApproval)
	}

	return resp.Secret.entry(), nil
}

// Delete implements secret.Provider.
func (p *Provider) Delete(ctx context.Context, scope secret.Scope, key string) (secret.Entry, error) {
	var resp mutation

	err := p.do(ctx, http.MethodDelete, secretPath(key), p.body(scope), &resp)
	if err != nil {
		return secret.Entry{}, notFound(err, key)
	}

	if resp.Secret == nil {
		return secret.Entry{}, fmt.Errorf("%w: %w", secret.ErrProvider, errApproval)
	}

	entry := resp.Secret.entry()
	entry.Value = ""

	return entry, nil
}

// ensureFolder creates the folder of the scope. Infisical creates missing
// parent folders, too, and rejects folders that already exist.
func (p *Provider) ensureFolder(ctx context.Context, scope secret.Scope) error {
	folder := path.Clean("/" + scope.Path)
	if folder == "/" {
		return nil
	}

	body := map[string]any{
		fieldProject:     p.cfg.ProjectID,
		fieldEnvironment: scope.Environment,
		"name":           path.Base(folder),
		"path":           path.Dir(folder),
	}

	err := p.do(ctx, http.MethodPost, "/api/v2/folders", body, nil)

	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusBadRequest &&
		strings.Contains(apiErr.Message, "already exists") {
		return nil
	}

	return err
}

func (p *Provider) query(scope secret.Scope) url.Values {
	return url.Values{
		fieldProject:             {p.cfg.ProjectID},
		fieldEnvironment:         {scope.Environment},
		"secretPath":             {scope.Path},
		"expandSecretReferences": {"false"},
		"includeImports":         {"false"},
	}
}

func (p *Provider) body(scope secret.Scope) map[string]any {
	return map[string]any{
		fieldProject:     p.cfg.ProjectID,
		fieldEnvironment: scope.Environment,
		"secretPath":     scope.Path,
		"type":           secretType,
	}
}

func secretPath(key string) string {
	return "/api/v4/secrets/" + url.PathEscape(key)
}

// apiError is an error response of the Infisical API.
type apiError struct {
	Status  int    `json:"-"`
	Name    string `json:"error"`
	Message string `json:"message"`
}

func (e *apiError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("infisical responded with %d %s", e.Status, http.StatusText(e.Status))
	}

	return fmt.Sprintf("infisical responded with %d %s: %s", e.Status, http.StatusText(e.Status), e.Message)
}

// isStatus reports whether err is an error response with status.
func isStatus(err error, status int) bool {
	var apiErr *apiError

	return errors.As(err, &apiErr) && apiErr.Status == status
}

// notFound reports a missing secret or folder as a missing secret.
func notFound(err error, key string) error {
	if isStatus(err, http.StatusNotFound) {
		return fmt.Errorf("%w: %s", secret.ErrNotFound, key)
	}

	return err
}

// do sends a request to the Infisical API and decodes the response into out.
// It signs in again once if the access token was rejected. Error responses
// are returned as *apiError, wrapped in secret.ErrProvider.
func (p *Provider) do(ctx context.Context, method, endpoint string, body, out any) error {
	for attempt := 0; ; attempt++ {
		token, err := p.accessToken(ctx)
		if err != nil {
			return err
		}

		err = p.send(ctx, method, endpoint, token, body, out)
		if attempt == 0 && isStatus(err, http.StatusUnauthorized) {
			p.resetToken(token)

			continue
		}

		return err
	}
}

func (p *Provider) send(ctx context.Context, method, endpoint, token string, body, out any) error {
	req, err := p.newRequest(ctx, method, endpoint, token, body)
	if err != nil {
		return err
	}

	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: failed to reach infisical: %w", secret.ErrProvider, err)
	}

	defer func() { _ = resp.Body.Close() }()

	limited := io.LimitReader(resp.Body, maxResponseSize)

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		apiErr := &apiError{Status: resp.StatusCode}
		// The body is optional detail, the status alone is the error.
		_ = json.NewDecoder(limited).Decode(apiErr)

		return fmt.Errorf("%w: %w", secret.ErrProvider, apiErr)
	}

	if out == nil {
		return nil
	}

	err = json.NewDecoder(limited).Decode(out)
	if err != nil {
		return fmt.Errorf("%w: failed to decode response: %w", secret.ErrProvider, err)
	}

	return nil
}

// newRequest creates a request that sends body as JSON unless it is nil,
// authenticated with token unless it is empty.
func (p *Provider) newRequest(ctx context.Context, method, endpoint, token string, body any) (*http.Request, error) {
	var reader io.Reader

	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("failed to encode request: %w", err)
		}

		reader = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, p.cfg.URL+endpoint, reader)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Accept", "application/json")

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	return req, nil
}

// accessToken returns a valid access token, signing in with Universal Auth
// if there is none or it is about to expire.
func (p *Provider) accessToken(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.token != "" && p.now().Before(p.expires) {
		return p.token, nil
	}

	var resp struct {
		AccessToken string `json:"accessToken"`
		ExpiresIn   int    `json:"expiresIn"`
	}

	endpoint, body, err := p.cfg.Auth.Login(ctx)
	if err != nil {
		return "", fmt.Errorf("%w: failed to sign in to infisical: %w", secret.ErrProvider, err)
	}

	err = p.send(ctx, http.MethodPost, endpoint, "", body, &resp)
	if err != nil {
		return "", fmt.Errorf("failed to sign in to infisical: %w", err)
	}

	p.token = resp.AccessToken
	p.expires = p.now().Add(time.Duration(resp.ExpiresIn)*time.Second - tokenLeeway)

	return p.token, nil
}

// resetToken forgets the access token if it is still token, so that the
// next request signs in again.
func (p *Provider) resetToken(token string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.token == token {
		p.token = ""
	}
}
