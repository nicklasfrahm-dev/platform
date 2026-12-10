package main

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/nicklasfrahm-dev/platform/pkg/auth"
	"github.com/nicklasfrahm-dev/platform/pkg/discovery"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/identity"
)

const (
	// testCode is the authorization code of the fake issuer.
	testCode = "test-code"
	// testRefreshToken is the refresh token of the fake issuer.
	testRefreshToken = "test-refresh-token"
	// testEmail is the email address of the user signing in.
	testEmail = "jane@example.com"
	// testKeyID identifies the signing key of the fake issuer.
	testKeyID = "test-key"
	// testIDToken is a stored ID token.
	testIDToken = "valid"
	// echoCmd prints its arguments as the token of Exec.
	echoCmd = "echo"
	// wantRejected is the error of tokens that the server does not accept.
	wantRejected = "server rejected the token"
)

// fakeIssuer is an OpenID Connect issuer that signs in immediately.
type fakeIssuer struct {
	*httptest.Server

	key *rsa.PrivateKey
	// state replaces the state of authorization responses if set.
	state string
	// lifetime is the lifetime of issued ID tokens.
	lifetime time.Duration

	mu        sync.Mutex
	nonce     string
	challenge string
	issued    []string
}

func newFakeIssuer(t *testing.T) *fakeIssuer {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	issuer := &fakeIssuer{key: key, lifetime: time.Hour}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", issuer.discovery)
	mux.HandleFunc("GET /keys", issuer.keys)
	mux.HandleFunc("GET /auth", issuer.authorize)
	mux.HandleFunc("POST /token", issuer.token)

	issuer.Server = httptest.NewServer(mux)
	t.Cleanup(issuer.Close)

	return issuer
}

func (f *fakeIssuer) discovery(writer http.ResponseWriter, _ *http.Request) {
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

func (f *fakeIssuer) keys(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
		Key: &f.key.PublicKey, KeyID: testKeyID, Algorithm: string(jose.RS256), Use: "sig",
	}}})
}

// authorize redirects back with the code right away, as if the user signed
// in.
func (f *fakeIssuer) authorize(writer http.ResponseWriter, req *http.Request) {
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
	if f.state != "" {
		state = f.state
	}

	redirect.RawQuery = url.Values{"code": {testCode}, "state": {state}}.Encode()
	http.Redirect(writer, req, redirect.String(), http.StatusFound) //nolint:gosec // The test controls the redirect.
}

// token exchanges the code, checking the PKCE verifier, or the refresh token.
func (f *fakeIssuer) token(writer http.ResponseWriter, req *http.Request) {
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
		if req.Form.Get("refresh_token") != testRefreshToken {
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
		"refresh_token": testRefreshToken,
	})
}

// sign returns an ID token for the client up.
func (f *fakeIssuer) sign(nonce string) (string, error) {
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: f.key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", testKeyID),
	)
	if err != nil {
		return "", fmt.Errorf("failed to create signer: %w", err)
	}

	now := time.Now()

	payload, err := json.Marshal(idTokenClaims{
		Issuer: f.URL, Subject: "jane", Audience: "up", Email: testEmail, Nonce: nonce,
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

// accepts reports whether token was issued by the issuer.
func (f *fakeIssuer) accepts(token string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Contains(f.issued, token)
}

// newUpServer accepts the bearer tokens that accept accepts as Jane.
func newUpServer(t *testing.T, accept func(string) bool) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		token, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
		if req.URL.Path != "/api/v1/whoami" || !ok || !accept(token) {
			http.Error(writer, "unauthorized", http.StatusUnauthorized)

			return
		}

		writeJSON(writer, identity.New(auth.Identity{
			Subject: "jane", Name: "Jane", Email: testEmail, Groups: []string{"org:team"},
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

// newTestSession returns a session with the client configuration of entry,
// whose browser follows the sign in.
func newTestSession(t *testing.T, entry server) (*session, *bytes.Buffer) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.yaml")

	err := (&clientConfig{Current: entry.Name, Servers: []server{entry}}).save(path)
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer

	return &session{
		configPath: path,
		stdin:      strings.NewReader(""),
		out:        &out,
		errOut:     &out,
		openURL: func(target string) error {
			go func() {
				resp, err := http.Get(target) //nolint:gosec,noctx // The test serves the URL.
				if err == nil {
					_ = resp.Body.Close()
				}
			}()

			return nil
		},
		httpClient: http.DefaultClient,
	}, &out
}

// oidcServer returns a server that signs in with issuer.
func oidcServer(serverURL, issuer string) server {
	return server{Name: testName, URL: serverURL, Config: discovery.ClientConfigurationSpec{
		Authentication: discovery.Authentication{Type: discovery.AuthenticationOIDC, OIDC: &discovery.OIDC{
			Issuer:      issuer,
			ClientID:    "up",
			RedirectURL: "http://localhost:0/callback",
		}},
	}}
}

func TestLoginOIDC(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		state   string
		reject  bool
		wantErr string
	}{
		{name: "signed in"},
		{name: "rejected by the server", reject: true, wantErr: wantRejected},
		{name: "unexpected state", state: "forged", wantErr: "unexpected state"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			issuer := newFakeIssuer(t)
			issuer.state = test.state
			upServer := newUpServer(t, func(token string) bool { return !test.reject && issuer.accepts(token) })
			sess, out := newTestSession(t, oidcServer(upServer.URL, issuer.URL))

			err := sess.login(t.Context(), "")
			assertError(t, err, test.wantErr)

			creds, loadErr := loadCredentials(credentialsPath(sess.configPath, testName))
			if loadErr != nil {
				t.Fatal(loadErr)
			}

			if test.wantErr != "" {
				if creds != nil {
					t.Fatalf("got credentials %+v, want none to be saved", creds)
				}

				return
			}

			assertOutput(t, out.String(), []string{"visit:", `Signed in to "prd" as Jane <jane@example.com>.`})
			assertPrivate(t, credentialsPath(sess.configPath, testName))

			if !issuer.accepts(creds.IDToken) || creds.RefreshToken != testRefreshToken || creds.Issuer != issuer.URL {
				t.Fatalf("got credentials %+v, want the issued tokens", creds)
			}
		})
	}
}

// assertPrivate checks that only the user may read the file at path.
func assertPrivate(t *testing.T, path string) {
	t.Helper()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("got mode %o, want 600", mode)
	}
}

func TestBearerTokenOIDC(t *testing.T) {
	t.Parallel()

	issuer := newFakeIssuer(t)
	valid := func(expiry time.Time, refresh string) *credentials {
		return &credentials{Issuer: issuer.URL, ClientID: "up", IDToken: testIDToken, RefreshToken: refresh, Expiry: expiry}
	}

	tests := []bearerTokenCase{
		{name: "valid token", creds: valid(time.Now().Add(time.Hour), ""), wantToken: testIDToken},
		{name: "expired token is refreshed", creds: valid(time.Now().Add(-time.Hour), testRefreshToken), wantIssued: true},
		{
			name:    "expired token without refresh token",
			creds:   valid(time.Now(), ""),
			wantErr: "Hint: Run `up login prd` to sign in.",
		},
		{
			name:    "token of another issuer",
			creds:   &credentials{Issuer: "https://other.example.com", ClientID: "up", IDToken: testIDToken},
			wantErr: "not signed in",
		},
		{name: "no credentials", wantErr: "not signed in"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			test.run(t, issuer)
		})
	}
}

// bearerTokenCase gets the token of a server with stored credentials.
type bearerTokenCase struct {
	name       string
	creds      *credentials
	wantIssued bool
	wantToken  string
	wantErr    string
}

func (test bearerTokenCase) run(t *testing.T, issuer *fakeIssuer) {
	t.Helper()

	entry := oidcServer("http://127.0.0.1:1", issuer.URL)
	sess, _ := newTestSession(t, entry)
	path := credentialsPath(sess.configPath, testName)

	if test.creds != nil {
		err := test.creds.save(path)
		if err != nil {
			t.Fatal(err)
		}
	}

	token, err := sess.bearerToken(t.Context(), entry)
	assertError(t, err, test.wantErr)

	if !test.wantIssued {
		if token != test.wantToken {
			t.Fatalf("got token %q, want %q", token, test.wantToken)
		}

		return
	}

	saved, err := loadCredentials(path)
	if err != nil {
		t.Fatal(err)
	}

	if !issuer.accepts(token) || saved.IDToken != token || saved.RefreshToken != testRefreshToken {
		t.Fatalf("got token %q and credentials %+v, want a refreshed token", token, saved)
	}
}

func TestLoginReusesCredentials(t *testing.T) {
	t.Parallel()

	issuer := newFakeIssuer(t)
	upServer := newUpServer(t, issuer.accepts)
	sess, out := newTestSession(t, oidcServer(upServer.URL, issuer.URL))

	err := sess.login(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}

	sess.openURL = func(string) error {
		t.Error("opened the browser, want the stored credentials to be reused")

		return nil
	}

	out.Reset()

	err = sess.login(t.Context(), testName)
	if err != nil {
		t.Fatal(err)
	}

	assertOutput(t, out.String(), []string{`Already signed in to "prd"`})
}

func TestLoginExec(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		exec    discovery.Exec
		wantOut string
		wantErr string
	}{
		{
			name:    "token printed",
			exec:    discovery.Exec{Cmd: echoCmd, Args: []string{"  exec-token  "}},
			wantOut: `Signed in to "prd" as Jane <jane@example.com> with echo.`,
		},
		{name: "no token printed", exec: discovery.Exec{Cmd: "true"}, wantErr: "printed no token"},
		{
			name:    "arguments are not run by a shell",
			exec:    discovery.Exec{Cmd: echoCmd, Args: []string{"$(id)"}},
			wantErr: wantRejected,
		},
		{name: "rejected by the server", exec: discovery.Exec{Cmd: echoCmd, Args: []string{"bad"}}, wantErr: "rejected"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			upServer := newUpServer(t, func(token string) bool { return token == "exec-token" })
			sess, out := newTestSession(t, server{Name: testName, URL: upServer.URL, Config: discovery.ClientConfigurationSpec{
				Authentication: discovery.Authentication{Type: discovery.AuthenticationExec, Exec: &test.exec},
			}})

			err := sess.login(t.Context(), "")
			assertError(t, err, test.wantErr)
			assertOutput(t, out.String(), []string{test.wantOut})

			_, statErr := os.Stat(credentialsPath(sess.configPath, testName))
			if !os.IsNotExist(statErr) {
				t.Fatalf("got %v, want no credentials for Exec", statErr)
			}
		})
	}
}

func TestLogout(t *testing.T) {
	t.Parallel()

	sess, _ := newTestSession(t, oidcServer("http://127.0.0.1:1", "https://auth.example.com"))

	err := (&credentials{IDToken: "token"}).save(credentialsPath(sess.configPath, testName))
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{`Signed out of "prd".`, `Not signed in to "prd".`} {
		out, err := run(t, "", "logout", "--config", sess.configPath)
		if err != nil {
			t.Fatal(err)
		}

		if out != want+"\n" {
			t.Fatalf("got %q, want %q", out, want)
		}
	}

	_, err = run(t, "", "logout", "--config", sess.configPath, "bogus")
	assertError(t, err, `unknown server "bogus"`)
}

func TestBearerClientOnlyAuthenticatesTheServer(t *testing.T) {
	t.Parallel()

	headers := make(chan string, 2)
	handler := http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		headers <- req.Header.Get("Authorization")
	})

	other := httptest.NewServer(handler)
	t.Cleanup(other.Close)

	upServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		handler(writer, req)
		http.Redirect(writer, req, other.URL, http.StatusFound)
	}))
	t.Cleanup(upServer.Close)

	sess := &session{httpClient: http.DefaultClient}

	client, err := sess.bearerClient(server{Name: testName, URL: upServer.URL}, "secret")
	if err != nil {
		t.Fatal(err)
	}

	resp, err := client.Get(upServer.URL) //nolint:noctx // The test bounds the time.
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if got := []string{<-headers, <-headers}; !slices.Equal(got, []string{"Bearer secret", ""}) {
		t.Fatalf("got headers %q, want the token only for the server", got)
	}
}

func TestListenLoopback(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		redirect  string
		wantHosts []string
	}{
		{name: "localhost on both", redirect: "http://localhost:0/callback", wantHosts: []string{"127.0.0.1", "::1"}},
		{name: "IP address only", redirect: "http://127.0.0.1:0/", wantHosts: []string{"127.0.0.1"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			redirect, err := url.Parse(test.redirect)
			if err != nil {
				t.Fatal(err)
			}

			listeners, err := listenLoopback(t.Context(), redirect)
			if err != nil {
				t.Fatal(err)
			}

			var hosts []string

			for _, listener := range listeners {
				t.Cleanup(func() { _ = listener.Close() })

				host, port, err := net.SplitHostPort(listener.Addr().String())
				if err != nil {
					t.Fatal(err)
				}

				if port != listenerPort(listeners[0]) {
					t.Fatalf("got port %s on %s, want the same port on all addresses", port, host)
				}

				hosts = append(hosts, host)
			}

			// Hosts without IPv6 only listen on IPv4.
			if !slices.Equal(hosts, test.wantHosts) && !slices.Equal(hosts, test.wantHosts[:1]) {
				t.Fatalf("got hosts %q, want %q", hosts, test.wantHosts)
			}
		})
	}
}
