package client

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/cli/browser"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/spf13/cobra"
	"golang.org/x/oauth2"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/pkg/discovery"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/identity"
)

const (
	// credentialsDir holds the credentials of the servers, next to the client
	// configuration.
	credentialsDir = "credentials"
	// refreshSkew refreshes ID tokens shortly before they expire, so that
	// they do not expire in flight.
	refreshSkew = time.Minute
	// apiTimeout bounds requests to the API of a server.
	apiTimeout = 30 * time.Second
	// maxResponseSize limits the size of the API responses read.
	maxResponseSize = 1 << 20
)

var (
	errNotSignedIn = errors.New("not signed in")
	errNoToken     = errors.New("command printed no token")
	errRejected    = errors.New("server rejected the token")
	errStatus      = errors.New("unexpected status")

	// ErrNotFound is returned by Get if the server has nothing at the path.
	ErrNotFound = errors.New("not found on server")
)

// Session is what the client commands that talk to a server need besides
// their flags.
type Session struct {
	// ConfigPath is the path of the client configuration.
	ConfigPath string
	Stdin      io.Reader
	Out        io.Writer
	ErrOut     io.Writer
	// OpenURL opens a URL in the browser.
	OpenURL func(string) error
	// HTTPClient sends the requests to the issuer and the server.
	HTTPClient *http.Client
}

// NewSession returns the session of a client command.
func NewSession(cmd *cobra.Command, configPath string) *Session {
	return &Session{
		ConfigPath: configPath,
		Stdin:      cmd.InOrStdin(),
		Out:        cmd.OutOrStdout(),
		ErrOut:     cmd.ErrOrStderr(),
		OpenURL:    openBrowser(),
		HTTPClient: http.DefaultClient,
	}
}

// openBrowser opens URLs in the browser. Its output is discarded, as browsers
// tend to log noise, and the URL is shown to open it by hand anyway.
func openBrowser() func(string) error {
	return func(target string) error {
		browser.Stdout = io.Discard
		browser.Stderr = io.Discard

		return browser.OpenURL(target)
	}
}

// Credentials are the tokens of a server with OIDC authentication.
type Credentials struct {
	// Issuer and ClientID are the ones the tokens were issued by and to, so
	// that a server that changed them requires signing in again.
	Issuer   string `json:"issuer"`
	ClientID string `json:"clientID"` //nolint:tagliatelle // Matches the client configuration.
	// IDToken is sent to the server as the bearer token.
	IDToken string `json:"idToken"`
	// RefreshToken renews IDToken without signing in again.
	RefreshToken string `json:"refreshToken,omitempty"`
	// Expiry is when IDToken expires.
	Expiry time.Time `json:"expiry"`
}

// CredentialsPath returns the path of the credentials of the server called
// name. Names are validated when servers are added.
func CredentialsPath(configPath, name string) string {
	return filepath.Join(filepath.Dir(configPath), credentialsDir, name+".json")
}

// LoadCredentials reads the credentials at path, or returns nil if there are
// none.
func LoadCredentials(path string) (*Credentials, error) {
	data, err := os.ReadFile(path) //nolint:gosec // The path is derived from the client configuration.
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil //nolint:nilnil // Missing credentials are valid.
	}

	if err != nil {
		return nil, fmt.Errorf("failed to read credentials: %w", err)
	}

	creds := &Credentials{}

	err = json.Unmarshal(data, creds)
	if err != nil {
		return nil, fmt.Errorf("failed to parse credentials %s: %w", path, err)
	}

	return creds, nil
}

// Save writes the credentials to path, which only the user may read.
func (c *Credentials) Save(path string) error {
	data, err := json.MarshalIndent(c, "", "  ") //nolint:gosec // The file stores credentials.
	if err != nil {
		return fmt.Errorf("failed to encode credentials: %w", err)
	}

	return writePrivateFile(path, data)
}

// matches reports whether the credentials were issued for cfg.
func (c *Credentials) matches(cfg *discovery.OIDC) bool {
	return c.Issuer == cfg.Issuer && c.ClientID == cfg.ClientID
}

// BearerToken returns the token that authenticates requests to entry. OIDC
// tokens are refreshed if they expire soon, Exec commands run every time.
func (s *Session) BearerToken(ctx context.Context, entry Server) (string, error) {
	err := entry.Config.Validate()
	if err != nil {
		return "", fmt.Errorf("invalid configuration of server %q: %w", entry.Name, err)
	}

	authn := entry.Config.Authentication
	if authn.Type == discovery.AuthenticationExec {
		return s.ExecToken(ctx, authn.Exec)
	}

	return s.oidcToken(ctx, entry)
}

// loginHint suggests to sign in to entry again.
func loginHint(entry Server) string {
	return "Run `up login " + entry.Name + "` to sign in."
}

// ExecToken runs the command and returns what it prints as the token. The
// command was reviewed when the server was added and runs without a shell.
func (s *Session) ExecToken(ctx context.Context, cfg *discovery.Exec) (string, error) {
	cmd := exec.CommandContext(ctx, cfg.Cmd, cfg.Args...) //nolint:gosec // Reviewed when the server was added.
	cmd.Stdin = s.Stdin
	cmd.Stderr = s.ErrOut

	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("failed to run %s: %w", cfg.Cmd, err)
	}

	token := strings.TrimSpace(string(out))
	if token == "" {
		return "", fmt.Errorf("%w: %s", errNoToken, cfg.Cmd)
	}

	return token, nil
}

// Whoami returns the identity that the server authenticates token as, which
// also checks that the server accepts it.
func (s *Session) Whoami(ctx context.Context, entry Server, token string) (identity.Identity, error) {
	data, err := s.Get(ctx, entry, token, "/api/v1/whoami", "application/json")
	if err != nil {
		return identity.Identity{}, err
	}

	var user identity.Identity

	err = json.Unmarshal(data, &user)
	if err != nil {
		return identity.Identity{}, fmt.Errorf("failed to decode identity: %w", err)
	}

	return user, nil
}

// Get requests path from the API of entry with token and returns the body of
// a successful response. The detail of a problem that the server reports is
// part of the error.
func (s *Session) Get(ctx context.Context, entry Server, token, path, accept string) ([]byte, error) {
	return s.Send(ctx, entry, token, http.MethodGet, path, nil, accept)
}

// Send sends a request with method to path of the API of entry with token
// and returns the body of a successful response. body is sent as JSON unless
// it is nil. The detail of a problem that the server reports is part of the
// error, and a missing resource is reported as ErrNotFound.
func (s *Session) Send(
	ctx context.Context,
	entry Server,
	token, method, path string,
	body any,
	accept string,
) ([]byte, error) {
	client, err := s.bearerClient(entry, token)
	if err != nil {
		return nil, err
	}

	req, err := newRequest(ctx, method, entry.URL+path, body)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Accept", accept+", application/problem+json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to reach server %q: %w", entry.Name, err)
	}

	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
	if err != nil {
		return nil, fmt.Errorf("failed to read response of server %q: %w", entry.Name, err)
	}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, responseError(entry, resp, data)
	}

	return data, nil
}

// responseError reports an error response of entry with the detail of the
// problem in its body.
func responseError(entry Server, resp *http.Response, body []byte) error {
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return cli.NewError(fmt.Errorf("%w: %s", errRejected, resp.Status)).WithHint(loginHint(entry))
	case http.StatusNotFound:
		return fmt.Errorf("%w %q: %s", ErrNotFound, entry.Name, problemDetail(resp.Status, body))
	default:
		return fmt.Errorf("%w from server %q: %s", errStatus, entry.Name, problemDetail(resp.Status, body))
	}
}

// newRequest creates a request that sends body as JSON unless it is nil.
func newRequest(ctx context.Context, method, endpoint string, body any) (*http.Request, error) {
	var reader io.Reader

	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("failed to encode request: %w", err)
		}

		reader = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	return req, nil
}

// problemDetail returns the detail of the RFC 9457 problem in body, or status
// if body is no problem.
func problemDetail(status string, body []byte) string {
	var problem struct {
		Detail string `json:"detail"`
	}

	err := json.Unmarshal(body, &problem)
	if err != nil || problem.Detail == "" {
		return status
	}

	return problem.Detail
}

// oidcToken returns the stored ID token of entry and refreshes it if it
// expires soon.
func (s *Session) oidcToken(ctx context.Context, entry Server) (string, error) {
	cfg := entry.Config.Authentication.OIDC
	path := CredentialsPath(s.ConfigPath, entry.Name)
	notSignedIn := cli.NewError(fmt.Errorf("%w to %q", errNotSignedIn, entry.Name)).WithHint(loginHint(entry))

	creds, err := LoadCredentials(path)
	if err != nil {
		return "", err
	}

	if creds == nil || !creds.matches(cfg) {
		return "", notSignedIn
	}

	if time.Until(creds.Expiry) > refreshSkew {
		return creds.IDToken, nil
	}

	if creds.RefreshToken == "" {
		return "", notSignedIn
	}

	refreshed, err := s.refresh(ctx, cfg, creds.RefreshToken)
	if err != nil {
		return "", fmt.Errorf("%w: %w", notSignedIn, err)
	}

	err = refreshed.Save(path)
	if err != nil {
		return "", err
	}

	return refreshed.IDToken, nil
}

// refresh renews the ID token with the refresh token.
func (s *Session) refresh(ctx context.Context, cfg *discovery.OIDC, refreshToken string) (*Credentials, error) {
	ctx = oidc.ClientContext(ctx, s.HTTPClient)

	client, err := NewOIDCClient(ctx, cfg, cfg.RedirectURL)
	if err != nil {
		return nil, err
	}

	token, err := client.Config.TokenSource(ctx, &oauth2.Token{RefreshToken: refreshToken}).Token()
	if err != nil {
		return nil, fmt.Errorf("failed to refresh token: %w", err)
	}

	creds, err := client.Credentials(ctx, token, "")
	if err != nil {
		return nil, err
	}

	// Issuers may keep the refresh token instead of rotating it.
	if creds.RefreshToken == "" {
		creds.RefreshToken = refreshToken
	}

	return creds, nil
}

// bearerClient returns a client that sends token to the host of entry only,
// so that redirects to other hosts do not leak it. Commands that call the API
// get token from BearerToken.
func (s *Session) bearerClient(entry Server, token string) (*http.Client, error) {
	serverURL, err := url.Parse(entry.URL)
	if err != nil {
		return nil, fmt.Errorf("invalid URL of server %q: %w", entry.Name, err)
	}

	base := s.HTTPClient.Transport
	if base == nil {
		base = http.DefaultTransport
	}

	return &http.Client{
		Transport: &bearerTransport{host: serverURL.Host, token: token, base: base},
		Timeout:   apiTimeout,
	}, nil
}

// DisplayName formats the name and email address of user.
func DisplayName(user identity.Identity) string {
	name, email := user.Status.Name, user.Status.Email

	switch {
	case name == "":
		return cmp.Or(email, user.Metadata.Name)
	case email == "" || email == name:
		return name
	default:
		return name + " <" + email + ">"
	}
}

// bearerTransport authenticates requests to host.
type bearerTransport struct {
	host  string
	token string
	base  http.RoundTripper
}

// RoundTrip adds the token to requests to the host.
func (t *bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host == t.host {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+t.token)
	}

	return t.base.RoundTrip(req) //nolint:wrapcheck // A transport must not wrap errors.
}

// writePrivateFile replaces the file at path atomically with data. Only the
// user may read it and its directory.
func writePrivateFile(path string, data []byte) error {
	dir := filepath.Dir(path)

	err := os.MkdirAll(dir, clientConfigDirMode)
	if err != nil {
		return fmt.Errorf("failed to create directory: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("failed to create %s: %w", path, err)
	}

	defer func() { _ = os.Remove(tmp.Name()) }()

	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}

	if err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}

	err = os.Rename(tmp.Name(), path)
	if err != nil {
		return fmt.Errorf("failed to save %s: %w", path, err)
	}

	return nil
}
