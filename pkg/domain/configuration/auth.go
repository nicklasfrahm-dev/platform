package configuration

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"

	"github.com/nicklasfrahm-dev/platform/pkg/telemetry"
)

const (
	// DefaultGitHubAPIURL is the base URL of the public GitHub REST API.
	DefaultGitHubAPIURL = "https://api.github.com"

	// jwtLifetime is the lifetime of the app JWT. GitHub allows at most 10m.
	jwtLifetime = 9 * time.Minute
	// jwtClockSkew backdates the JWT to tolerate clock drift.
	jwtClockSkew = time.Minute
	// tokenRefreshMargin renews installation tokens before they expire.
	tokenRefreshMargin = 5 * time.Minute
	// tokenRequestTimeout bounds the request for an installation token.
	tokenRequestTimeout = 30 * time.Second
)

var (
	// ErrInvalidPrivateKey is returned if the GitHub App private key cannot be parsed.
	ErrInvalidPrivateKey = errors.New("invalid private key")
	// ErrTokenRequest is returned if GitHub refuses to issue an installation token.
	ErrTokenRequest = errors.New("installation token request failed")
)

// Authenticator provides credentials for Git operations.
type Authenticator interface {
	// AuthMethod returns the credentials to use. A nil method means anonymous access.
	AuthMethod(ctx context.Context) (transport.AuthMethod, error)
}

// Anonymous accesses public repositories without credentials.
type Anonymous struct{}

// AuthMethod implements Authenticator.
//
//nolint:ireturn // The interface is defined by go-git.
func (Anonymous) AuthMethod(context.Context) (transport.AuthMethod, error) {
	return nil, nil //nolint:nilnil // go-git interprets a nil method as anonymous access.
}

// GitHubApp authenticates as a GitHub App installation.
type GitHubApp struct {
	appID          int64
	installationID int64
	key            *rsa.PrivateKey
	apiURL         string
	client         *http.Client
	now            func() time.Time

	mu        sync.Mutex
	token     string
	expiresAt time.Time
}

// NewGitHubApp creates an authenticator for a GitHub App installation from
// the app's PEM-encoded private key (PKCS #1 or PKCS #8).
func NewGitHubApp(appID, installationID int64, privateKeyPEM []byte, apiURL string) (*GitHubApp, error) {
	block, _ := pem.Decode(privateKeyPEM)
	if block == nil {
		return nil, fmt.Errorf("%w: no PEM block found", ErrInvalidPrivateKey)
	}

	key, err := parsePrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}

	if apiURL == "" {
		apiURL = DefaultGitHubAPIURL
	}

	return &GitHubApp{
		appID:          appID,
		installationID: installationID,
		key:            key,
		apiURL:         strings.TrimSuffix(apiURL, "/"),
		client:         telemetry.NewHTTPClient(tokenRequestTimeout),
		now:            time.Now,
	}, nil
}

func parsePrivateKey(der []byte) (*rsa.PrivateKey, error) {
	pkcs1, err := x509.ParsePKCS1PrivateKey(der)
	if err == nil {
		return pkcs1, nil
	}

	parsed, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidPrivateKey, err)
	}

	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%w: expected an RSA key, got %T", ErrInvalidPrivateKey, parsed)
	}

	return key, nil
}

// AuthMethod implements Authenticator.
//
//nolint:ireturn // The interface is defined by go-git.
func (a *GitHubApp) AuthMethod(ctx context.Context) (transport.AuthMethod, error) {
	token, err := a.Token(ctx)
	if err != nil {
		return nil, err
	}

	return &githttp.BasicAuth{Username: "x-access-token", Password: token}, nil
}

// Token returns a cached installation access token, requesting a new one
// shortly before the cached token expires.
func (a *GitHubApp) Token(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.token != "" && a.now().Add(tokenRefreshMargin).Before(a.expiresAt) {
		return a.token, nil
	}

	token, expiresAt, err := a.requestToken(ctx)
	if err != nil {
		return "", err
	}

	a.token, a.expiresAt = token, expiresAt

	return token, nil
}

// installationToken is the response of the GitHub installation token API.
type installationToken struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"` //nolint:tagliatelle // Defined by the GitHub API.
}

func (a *GitHubApp) requestToken(ctx context.Context) (string, time.Time, error) {
	jwt, err := a.signJWT()
	if err != nil {
		return "", time.Time{}, err
	}

	url := fmt.Sprintf("%s/app/installations/%d/access_tokens", a.apiURL, a.installationID)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("failed to create token request: %w", err)
	}

	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("X-Github-Api-Version", "2022-11-28")

	resp, err := a.client.Do(req)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("failed to request installation token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusCreated {
		return "", time.Time{}, fmt.Errorf("%w: unexpected status %s", ErrTokenRequest, resp.Status)
	}

	var body installationToken

	err = json.NewDecoder(resp.Body).Decode(&body)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("failed to decode installation token: %w", err)
	}

	return body.Token, body.ExpiresAt, nil
}

// signJWT creates the RS256-signed JWT that authenticates the app itself.
func (a *GitHubApp) signJWT() (string, error) {
	now := a.now()

	header, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	if err != nil {
		return "", fmt.Errorf("failed to encode JWT header: %w", err)
	}

	claims, err := json.Marshal(map[string]any{
		"iat": now.Add(-jwtClockSkew).Unix(),
		"exp": now.Add(jwtLifetime).Unix(),
		"iss": strconv.FormatInt(a.appID, 10),
	})
	if err != nil {
		return "", fmt.Errorf("failed to encode JWT claims: %w", err)
	}

	encoding := base64.RawURLEncoding
	signingInput := encoding.EncodeToString(header) + "." + encoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signingInput))

	signature, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("failed to sign JWT: %w", err)
	}

	return signingInput + "." + encoding.EncodeToString(signature), nil
}
