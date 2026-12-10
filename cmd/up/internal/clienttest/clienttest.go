// Package clienttest provides the fixtures of the tests of the client
// commands: an OpenID Connect issuer, an up server and the client
// configuration of a session that signs in with them.
package clienttest

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
	"github.com/nicklasfrahm-dev/platform/pkg/auth"
	"github.com/nicklasfrahm-dev/platform/pkg/discovery"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/identity"
)

const (
	// IssuerURL is the OpenID Connect issuer served to the clients.
	IssuerURL = "https://auth.example.com"
	// ServerName is the name of the added server.
	ServerName = "prd"
)

const (
	// testCode is the authorization code of the fake issuer.
	testCode = "test-code"
	// RefreshToken is the refresh token of the fake issuer.
	RefreshToken = "test-refresh-token"
	// Email is the email address of the user signing in.
	Email = "jane@example.com"
	// testKeyID identifies the signing key of the fake issuer.
	testKeyID = "test-key"
	// keyBits is the size of the signing key of the fake issuer.
	keyBits = 2048
	// IDToken is a stored ID token.
	IDToken = "valid"
	// EchoCmd prints its arguments as the token of Exec.
	EchoCmd = "echo"
	// Rejected is the error of tokens that the server does not accept.
	Rejected = "server rejected the token"
)

// Issuer is an OpenID Connect issuer that signs in immediately.
type Issuer struct {
	*httptest.Server

	key *rsa.PrivateKey
	// State replaces the state of authorization responses if set.
	State string
	// lifetime is the lifetime of issued ID tokens.
	lifetime time.Duration

	mu        sync.Mutex
	nonce     string
	challenge string
	issued    []string
}

// NewIssuer starts an issuer that is stopped when the test ends.
func NewIssuer(t *testing.T) *Issuer {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, keyBits)
	if err != nil {
		t.Fatal(err)
	}

	issuer := &Issuer{key: key, lifetime: time.Hour}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", issuer.discovery)
	mux.HandleFunc("GET /keys", issuer.keys)
	mux.HandleFunc("GET /auth", issuer.authorize)
	mux.HandleFunc("POST /token", issuer.token)

	issuer.Server = httptest.NewServer(mux)
	t.Cleanup(issuer.Close)

	return issuer
}

// Accepts reports whether token was issued by the issuer.
func (f *Issuer) Accepts(token string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Contains(f.issued, token)
}

func (f *Issuer) discovery(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, map[string]any{
		"issuer":                                f.URL,
		"authorization_endpoint":                f.URL + "/auth",
		"token_endpoint":                        f.URL + "/token",
		"jwks_uri":                              f.URL + "/keys",
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
	})
}

func (f *Issuer) keys(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
		Key: &f.key.PublicKey, KeyID: testKeyID, Algorithm: string(jose.RS256), Use: "sig",
	}}})
}

// authorize redirects back with the code right away, as if the user signed
// in.
func (f *Issuer) authorize(writer http.ResponseWriter, req *http.Request) {
	query := req.URL.Query()
	if query.Get("client_id") != "up" || query.Get("code_challenge_method") != "S256" ||
		!slices.Contains(strings.Fields(query.Get("scope")), "offline_access") {
		http.Error(writer, "unexpected authorization request", http.StatusBadRequest)

		return
	}

	f.mu.Lock()
	f.nonce = query.Get("nonce")
	f.challenge = query.Get("code_challenge")
	f.mu.Unlock()

	redirect, err := url.Parse(query.Get("redirect_uri"))
	if err != nil {
		http.Error(writer, err.Error(), http.StatusBadRequest)

		return
	}

	state := query.Get("state")
	if f.State != "" {
		state = f.State
	}

	redirect.RawQuery = url.Values{"code": {testCode}, "state": {state}}.Encode()
	http.Redirect(writer, req, redirect.String(), http.StatusFound) //nolint:gosec // The test controls the redirect.
}

// token exchanges the code, checking the PKCE verifier, or the refresh token.
func (f *Issuer) token(writer http.ResponseWriter, req *http.Request) {
	err := req.ParseForm()
	if err != nil {
		http.Error(writer, err.Error(), http.StatusBadRequest)

		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	nonce := ""

	switch req.Form.Get("grant_type") {
	case "authorization_code":
		sum := sha256.Sum256([]byte(req.Form.Get("code_verifier")))
		if req.Form.Get("code") != testCode || base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge {
			http.Error(writer, `{"error":"invalid_grant"}`, http.StatusBadRequest)

			return
		}

		nonce = f.nonce
	case "refresh_token":
		if req.Form.Get("refresh_token") != RefreshToken {
			http.Error(writer, `{"error":"invalid_grant"}`, http.StatusBadRequest)

			return
		}
	default:
		http.Error(writer, `{"error":"unsupported_grant_type"}`, http.StatusBadRequest)

		return
	}

	idToken, err := f.sign(nonce)
	if err != nil {
		http.Error(writer, err.Error(), http.StatusInternalServerError)

		return
	}

	f.issued = append(f.issued, idToken)

	writeJSON(writer, map[string]any{
		"access_token":  "access",
		"token_type":    "Bearer",
		"expires_in":    int(f.lifetime.Seconds()),
		"id_token":      idToken,
		"refresh_token": RefreshToken,
	})
}

// sign returns an ID token for the client up.
func (f *Issuer) sign(nonce string) (string, error) {
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: f.key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", testKeyID),
	)
	if err != nil {
		return "", fmt.Errorf("failed to create signer: %w", err)
	}

	now := time.Now()

	payload, err := json.Marshal(idTokenClaims{
		Issuer: f.URL, Subject: "jane", Audience: "up", Email: Email, Nonce: nonce,
		IssuedAt: now.Unix(), Expiry: now.Add(f.lifetime).Unix(),
	})
	if err != nil {
		return "", fmt.Errorf("failed to encode claims: %w", err)
	}

	signed, err := signer.Sign(payload)
	if err != nil {
		return "", fmt.Errorf("failed to sign: %w", err)
	}

	token, err := signed.CompactSerialize()
	if err != nil {
		return "", fmt.Errorf("failed to serialize: %w", err)
	}

	return token, nil
}

// idTokenClaims are the claims of the ID tokens of the fake issuer.
type idTokenClaims struct {
	Issuer   string `json:"iss"`
	Subject  string `json:"sub"`
	Audience string `json:"aud"`
	Email    string `json:"email"`
	Nonce    string `json:"nonce"`
	IssuedAt int64  `json:"iat"`
	Expiry   int64  `json:"exp"`
}

// NewUpServer accepts the bearer tokens that accept accepts as Jane.
func NewUpServer(t *testing.T, accept func(string) bool) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		token, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
		if req.URL.Path != "/api/v1/whoami" || !ok || !accept(token) {
			http.Error(writer, "unauthorized", http.StatusUnauthorized)

			return
		}

		writeJSON(writer, identity.New(auth.Identity{
			Subject: "jane", Name: "Jane", Email: Email, Groups: []string{"org:team"},
			Expiry: time.Now().Add(time.Hour),
		}))
	}))
	t.Cleanup(server.Close)

	return server
}

func writeJSON(writer http.ResponseWriter, value any) {
	writer.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(writer).Encode(value) //nolint:errchkjson // Test fixtures.
}

// NewTestSession returns a session with the client configuration of entry,
// whose browser follows the sign in.
func NewTestSession(t *testing.T, entry client.Server) (*client.Session, *bytes.Buffer) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.yaml")

	err := (&client.Config{Current: entry.Name, Servers: []client.Server{entry}}).Save(path)
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer

	return &client.Session{
		ConfigPath: path,
		Stdin:      strings.NewReader(""),
		Out:        &out,
		ErrOut:     &out,
		OpenURL: func(target string) error {
			go func() {
				resp, err := http.Get(target) //nolint:gosec,noctx // The test serves the URL.
				if err == nil {
					_ = resp.Body.Close()
				}
			}()

			return nil
		},
		HTTPClient: http.DefaultClient,
	}, &out
}

// OIDCServer returns a server that signs in with issuer.
func OIDCServer(serverURL, issuer string) client.Server {
	return client.Server{Name: ServerName, URL: serverURL, Config: discovery.ClientConfigurationSpec{
		Authentication: discovery.Authentication{Type: discovery.AuthenticationOIDC, OIDC: &discovery.OIDC{
			Issuer:      issuer,
			ClientID:    "up",
			RedirectURL: "http://localhost:0/callback",
		}},
	}}
}
