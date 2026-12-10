package main

import (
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

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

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
)

// session is what the client commands that talk to a server need besides
// their flags.
type session struct {
	// configPath is the path of the client configuration.
	configPath string
	stdin      io.Reader
	out        io.Writer
	errOut     io.Writer
	// openURL opens a URL in the browser.
	openURL func(string) error
	// httpClient sends the requests to the issuer and the server.
	httpClient *http.Client
}

// credentials are the tokens of a server with OIDC authentication.
type credentials struct {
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

// credentialsPath returns the path of the credentials of the server called
// name. Names are validated when servers are added.
func credentialsPath(configPath, name string) string {
	return filepath.Join(filepath.Dir(configPath), credentialsDir, name+".json")
}

// loadCredentials reads the credentials at path, or returns nil if there are
// none.
func loadCredentials(path string) (*credentials, error) {
	data, err := os.ReadFile(path) //nolint:gosec // The path is derived from the client configuration.
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil //nolint:nilnil // Missing credentials are valid.
	}

	if err != nil {
		return nil, fmt.Errorf("failed to read credentials: %w", err)
	}

	creds := &credentials{}

	err = json.Unmarshal(data, creds)
	if err != nil {
		return nil, fmt.Errorf("failed to parse credentials %s: %w", path, err)
	}

	return creds, nil
}

// save writes the credentials to path, which only the user may read.
func (c *credentials) save(path string) error {
	data, err := json.MarshalIndent(c, "", "  ") //nolint:gosec // The file stores credentials.
	if err != nil {
		return fmt.Errorf("failed to encode credentials: %w", err)
	}

	return writePrivateFile(path, data)
}

// matches reports whether the credentials were issued for cfg.
func (c *credentials) matches(cfg *discovery.OIDC) bool {
	return c.Issuer == cfg.Issuer && c.ClientID == cfg.ClientID
}

// bearerToken returns the token that authenticates requests to entry. OIDC
// tokens are refreshed if they expire soon, Exec commands run every time.
func (s *session) bearerToken(ctx context.Context, entry server) (string, error) {
	err := entry.Config.Validate()
	if err != nil {
		return "", fmt.Errorf("invalid configuration of server %q: %w", entry.Name, err)
	}

	authn := entry.Config.Authentication
	if authn.Type == discovery.AuthenticationExec {
		return s.execToken(ctx, authn.Exec)
	}

	return s.oidcToken(ctx, entry)
}

// loginHint suggests to sign in to entry again.
func loginHint(entry server) string {
	return "Run `up login " + entry.Name + "` to sign in."
}

// oidcToken returns the stored ID token of entry and refreshes it if it
// expires soon.
func (s *session) oidcToken(ctx context.Context, entry server) (string, error) {
	cfg := entry.Config.Authentication.OIDC
	path := credentialsPath(s.configPath, entry.Name)
	notSignedIn := newCLIError(fmt.Errorf("%w to %q", errNotSignedIn, entry.Name)).WithHint(loginHint(entry))

	creds, err := loadCredentials(path)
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

	err = refreshed.save(path)
	if err != nil {
		return "", err
	}

	return refreshed.IDToken, nil
}

// refresh renews the ID token with the refresh token.
func (s *session) refresh(ctx context.Context, cfg *discovery.OIDC, refreshToken string) (*credentials, error) {
	ctx = oidc.ClientContext(ctx, s.httpClient)

	client, err := newOIDCClient(ctx, cfg, cfg.RedirectURL)
	if err != nil {
		return nil, err
	}

	token, err := client.config.TokenSource(ctx, &oauth2.Token{RefreshToken: refreshToken}).Token()
	if err != nil {
		return nil, fmt.Errorf("failed to refresh token: %w", err)
	}

	creds, err := client.credentials(ctx, token, "")
	if err != nil {
		return nil, err
	}

	// Issuers may keep the refresh token instead of rotating it.
	if creds.RefreshToken == "" {
		creds.RefreshToken = refreshToken
	}

	return creds, nil
}

// execToken runs the command and returns what it prints as the token. The
// command was reviewed when the server was added and runs without a shell.
func (s *session) execToken(ctx context.Context, cfg *discovery.Exec) (string, error) {
	cmd := exec.CommandContext(ctx, cfg.Cmd, cfg.Args...) //nolint:gosec // Reviewed when the server was added.
	cmd.Stdin = s.stdin
	cmd.Stderr = s.errOut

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

// bearerClient returns a client that sends token to the host of entry only,
// so that redirects to other hosts do not leak it. Commands that call the API
// get token from bearerToken.
func (s *session) bearerClient(entry server, token string) (*http.Client, error) {
	serverURL, err := url.Parse(entry.URL)
	if err != nil {
		return nil, fmt.Errorf("invalid URL of server %q: %w", entry.Name, err)
	}

	base := s.httpClient.Transport
	if base == nil {
		base = http.DefaultTransport
	}

	return &http.Client{
		Transport: &bearerTransport{host: serverURL.Host, token: token, base: base},
		Timeout:   apiTimeout,
	}, nil
}

// whoami returns the identity that the server authenticates token as, which
// also checks that the server accepts it.
func (s *session) whoami(ctx context.Context, entry server, token string) (identity.Identity, error) {
	client, err := s.bearerClient(entry, token)
	if err != nil {
		return identity.Identity{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, entry.URL+"/api/v1/whoami", nil)
	if err != nil {
		return identity.Identity{}, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return identity.Identity{}, fmt.Errorf("failed to reach server %q: %w", entry.Name, err)
	}

	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return identity.Identity{}, newCLIError(fmt.Errorf("%w: %s", errRejected, resp.Status)).
			WithHint(loginHint(entry))
	default:
		return identity.Identity{}, fmt.Errorf("%w from server %q: %s", errStatus, entry.Name, resp.Status)
	}

	var user identity.Identity

	err = json.NewDecoder(io.LimitReader(resp.Body, maxResponseSize)).Decode(&user)
	if err != nil {
		return identity.Identity{}, fmt.Errorf("failed to decode identity: %w", err)
	}

	return user, nil
}

// displayName formats the name and email address of user.
func displayName(user identity.Identity) string {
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
