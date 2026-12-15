package auth_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/nicklasfrahm-dev/platform/pkg/auth"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const (
	clientID     = "up"
	redirectURL  = "http://up.test" + callbackPath
	keyID        = "test"
	callbackPath = "/"
	authCode     = "secret"
	paramCode    = "code"
	paramState   = "state"
	headerAccept = "Accept"
	apiPath      = "/api/v1/services"
	overview     = "/app/"
	subject      = "1234"
	pagePath     = "/app/clusters/cph02?tab=instances"
	acceptHTML   = "text/html,application/xhtml+xml"
	groupAdmins  = "org:admins"
	username     = "octocat"
)

// provider is a minimal OpenID Connect issuer. It issues an ID token for the
// last authorization request, after checking the PKCE verifier.
type provider struct {
	server *httptest.Server
	key    *rsa.PrivateKey

	mu        sync.Mutex
	nonce     string
	challenge string
	groups    []string
	// traceparent is the trace context of the last token request.
	traceparent string
}

func newProvider(t *testing.T) *provider {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	prov := &provider{key: key}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", prov.discovery)
	mux.HandleFunc("GET /keys", prov.keys)
	mux.HandleFunc("POST /token", prov.token)

	prov.server = httptest.NewServer(mux)
	t.Cleanup(prov.server.Close)

	return prov
}

func (p *provider) discovery(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, map[string]any{
		"issuer":                                p.server.URL,
		"authorization_endpoint":                p.server.URL + "/auth",
		"token_endpoint":                        p.server.URL + "/token",
		"jwks_uri":                              p.server.URL + "/keys",
		"id_token_signing_alg_values_supported": []string{"RS256"},
	})
}

func (p *provider) keys(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
		Key:       &p.key.PublicKey,
		KeyID:     keyID,
		Algorithm: string(jose.RS256),
		Use:       "sig",
	}}})
}

func (p *provider) token(writer http.ResponseWriter, req *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.traceparent = req.Header.Get("Traceparent")

	sum := sha256.Sum256([]byte(req.PostFormValue("code_verifier")))
	if req.PostFormValue(paramCode) != authCode || req.PostFormValue("client_id") != clientID ||
		base64.RawURLEncoding.EncodeToString(sum[:]) != p.challenge {
		writer.WriteHeader(http.StatusBadRequest)
		writeJSON(writer, map[string]string{"error": "invalid_grant"})

		return
	}

	token, err := p.issue(clientID, p.nonce, time.Hour, p.groups)
	if err != nil {
		writer.WriteHeader(http.StatusInternalServerError)

		return
	}

	writeJSON(writer, map[string]any{"access_token": "access", "token_type": "Bearer", "id_token": token})
}

// authorize records an authorization request like a user signing in.
func (p *provider) authorize(t *testing.T, location string, groups []string) string {
	t.Helper()

	target, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}

	query := target.Query()
	if !strings.HasPrefix(location, p.server.URL+"/auth?") || query.Get("code_challenge_method") != "S256" {
		t.Fatalf("unexpected authorization request %s", location)
	}

	p.mu.Lock()
	p.nonce, p.challenge, p.groups = query.Get("nonce"), query.Get("code_challenge"), groups
	p.mu.Unlock()

	return query.Get(paramState)
}

// sign issues an ID token for use as a bearer token or fails the test.
func (p *provider) sign(t *testing.T, audience string, lifetime time.Duration, groups []string) string {
	t.Helper()

	token, err := p.issue(audience, "", lifetime, groups)
	if err != nil {
		t.Fatal(err)
	}

	return token
}

// issue issues an ID token.
func (p *provider) issue(audience, nonce string, lifetime time.Duration, groups []string) (string, error) {
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: p.key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", keyID),
	)
	if err != nil {
		return "", fmt.Errorf("failed to create signer: %w", err)
	}

	now := time.Now()

	payload, err := json.Marshal(map[string]any{
		"iss":                p.server.URL,
		"sub":                subject,
		"aud":                audience,
		"iat":                now.Unix(),
		"exp":                now.Add(lifetime).Unix(),
		"nonce":              nonce,
		"preferred_username": username,
		"email":              "octocat@example.com",
		"groups":             groups,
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

func writeJSON(writer http.ResponseWriter, value any) {
	writer.Header().Set("Content-Type", "application/json")

	err := json.NewEncoder(writer).Encode(value)
	if err != nil {
		http.Error(writer, err.Error(), http.StatusInternalServerError)
	}
}

// newHandler returns the authenticated handler of up in miniature: it echoes
// the name of the signed in user.
func newHandler(t *testing.T, prov *provider, groups ...string) http.Handler {
	t.Helper()

	authenticator, err := auth.New(t.Context(), auth.Config{
		IssuerURL:     prov.server.URL,
		ClientID:      clientID,
		RedirectURL:   redirectURL,
		AllowedGroups: groups,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	authenticator.Register(mux)
	mux.HandleFunc("/", func(writer http.ResponseWriter, req *http.Request) {
		identity, _ := auth.FromContext(req.Context())
		_, _ = io.WriteString(writer, identity.Name)
	})

	return authenticator.Require(mux, "/healthz", "/app/static/")
}

// response is a handled request.
type response struct {
	status  int
	header  http.Header
	cookies []*http.Cookie
	body    string
}

func (r response) location() string {
	return r.header.Get("Location")
}

func serve(handler http.Handler, method, target string, header http.Header, cookies ...*http.Cookie) response {
	req := httptest.NewRequestWithContext(context.Background(), method, target, nil)
	maps.Copy(req.Header, header)

	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)

	result := recorder.Result()
	defer func() { _ = result.Body.Close() }()

	return response{
		status:  result.StatusCode,
		header:  result.Header,
		cookies: result.Cookies(),
		body:    recorder.Body.String(),
	}
}

func cookie(t *testing.T, res response, prefix string) *http.Cookie {
	t.Helper()

	for _, c := range res.cookies {
		if strings.HasPrefix(c.Name, prefix) {
			return c
		}
	}

	t.Fatalf("no cookie %s* in response", prefix)

	return nil
}

// signIn runs the sign in from an unauthenticated page request to the
// callback and returns the response of the callback.
func signIn(t *testing.T, prov *provider, handler http.Handler, groups []string) response {
	t.Helper()

	res := serve(handler, http.MethodGet, pagePath, http.Header{headerAccept: {acceptHTML}})
	if res.status != http.StatusFound {
		t.Fatalf("page: got status %d, want %d", res.status, http.StatusFound)
	}

	res = serve(handler, http.MethodGet, res.location(), nil)
	state := prov.authorize(t, res.location(), groups)
	flow := cookie(t, res, "up_login_")

	callback := callbackPath + "?" + url.Values{paramCode: {authCode}, paramState: {state}}.Encode()

	return serve(handler, http.MethodGet, callback, nil, flow)
}

func TestSignIn(t *testing.T) {
	t.Parallel()

	prov := newProvider(t)
	handler := newHandler(t, prov)

	res := signIn(t, prov, handler, nil)
	if res.status != http.StatusFound || res.location() != pagePath {
		t.Fatalf("callback: got %d to %q, want %d to %q",
			res.status, res.location(), http.StatusFound, pagePath)
	}

	session := cookie(t, res, "up_session")
	if !session.HttpOnly || session.Secure || session.Path != "/" {
		t.Fatalf("unexpected session cookie %+v", session)
	}

	res = serve(handler, http.MethodGet, pagePath, nil, session)

	if res.status != http.StatusOK || res.body != username {
		t.Fatalf("got %d %q, want %d %q", res.status, res.body, http.StatusOK, username)
	}
}

// The test sets the global propagator, which the client of the issuer uses,
// so it must not run in parallel.
//
//nolint:paralleltest
func TestExchangeContinuesTrace(t *testing.T) {
	previous := otel.GetTextMapPropagator()

	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTextMapPropagator(previous) })

	traceID := trace.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	parent := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     trace.SpanID{1, 2, 3, 4, 5, 6, 7, 8},
		TraceFlags: trace.FlagsSampled,
		Remote:     true,
	})

	prov := newProvider(t)
	handler := newHandler(t, prov)
	traced := http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		handler.ServeHTTP(writer, req.WithContext(trace.ContextWithSpanContext(req.Context(), parent)))
	})

	signIn(t, prov, traced, nil)

	prov.mu.Lock()
	got := prov.traceparent
	prov.mu.Unlock()

	if !strings.HasPrefix(got, "00-"+traceID.String()+"-") {
		t.Errorf("token request traceparent = %q, want trace %s", got, traceID)
	}
}

func TestSignInAllowedGroups(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		groups   []string
		location string
	}{
		{name: "member", groups: []string{"org:users", groupAdmins}, location: pagePath},
		{
			name:     "not a member",
			groups:   []string{"org:users"},
			location: auth.HomePath + "?" + auth.ReasonParam + "=" + auth.ReasonDenied,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			prov := newProvider(t)

			res := signIn(t, prov, newHandler(t, prov, groupAdmins), test.groups)
			if res.location() != test.location {
				t.Fatalf("got redirect to %q, want %q", res.location(), test.location)
			}
		})
	}
}

func TestCallbackFailures(t *testing.T) {
	t.Parallel()

	failed := auth.HomePath + "?" + auth.ReasonParam + "=" + auth.ReasonFailed

	tests := []struct {
		name  string
		query url.Values
	}{
		{name: "provider error", query: url.Values{"error": {"access_denied"}}},
		{name: "unknown state", query: url.Values{paramCode: {authCode}, paramState: {"unknown"}}},
		{name: "missing state", query: url.Values{paramCode: {authCode}}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			prov := newProvider(t)

			res := serve(newHandler(t, prov), http.MethodGet, callbackPath+"?"+test.query.Encode(), nil)
			if res.status != http.StatusFound || res.location() != failed {
				t.Fatalf("got %d to %q, want %d to %q",
					res.status, res.location(), http.StatusFound, failed)
			}
		})
	}
}

func TestCallbackRejectsNonceMismatch(t *testing.T) {
	t.Parallel()

	prov := newProvider(t)
	handler := newHandler(t, prov)

	res := serve(handler, http.MethodGet, auth.LoginPath, nil)
	state := prov.authorize(t, res.location(), nil)
	flow := cookie(t, res, "up_login_")
	challenge := prov.challenge

	// The provider issues an ID token with the nonce of a second sign in for
	// the code of the first one, which must not be accepted.
	second := serve(handler, http.MethodGet, auth.LoginPath, nil)
	prov.authorize(t, second.location(), nil)
	prov.challenge = challenge

	callback := callbackPath + "?" + url.Values{paramCode: {authCode}, paramState: {state}}.Encode()

	res = serve(handler, http.MethodGet, callback, nil, flow)
	if !strings.Contains(res.location(), auth.ReasonFailed) {
		t.Fatalf("got redirect to %q, want a failed sign in", res.location())
	}
}

func TestRequire(t *testing.T) {
	t.Parallel()

	prov := newProvider(t)
	handler := newHandler(t, prov)
	login := auth.LoginPath + "?" + url.Values{auth.RedirectParam: {pagePath}}.Encode()

	tests := []struct {
		name     string
		path     string
		accept   string
		status   int
		location string
	}{
		{name: "public path", path: "/healthz", status: http.StatusOK},
		{name: "public prefix", path: "/app/static/app.css", status: http.StatusOK},
		{name: "sign in route", path: auth.LoginPath, status: http.StatusFound},
		{
			name:     "redirect URL without authorization response",
			path:     "/?tab=nodes",
			accept:   acceptHTML,
			status:   http.StatusFound,
			location: auth.LoginPath + "?" + url.Values{auth.RedirectParam: {"/?tab=nodes"}}.Encode(),
		},
		{name: "page", path: pagePath, accept: acceptHTML, status: http.StatusFound, location: login},
		{name: "event stream", path: "/app/events/overview", accept: "text/event-stream", status: http.StatusUnauthorized},
		{name: "api", path: apiPath, accept: "application/json", status: http.StatusUnauthorized},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			res := serve(handler, http.MethodGet, test.path, http.Header{headerAccept: {test.accept}})
			if res.status != test.status {
				t.Fatalf("got status %d, want %d", res.status, test.status)
			}

			if test.location != "" && res.location() != test.location {
				t.Fatalf("got redirect to %q, want %q", res.location(), test.location)
			}

			if test.status == http.StatusUnauthorized && res.header.Get("WWW-Authenticate") != "Bearer" {
				t.Fatal("missing WWW-Authenticate header")
			}
		})
	}
}

func TestRequireBearer(t *testing.T) {
	t.Parallel()

	prov := newProvider(t)
	handler := newHandler(t, prov, groupAdmins)
	admins := []string{groupAdmins}

	tests := []struct {
		name   string
		token  string
		status int
	}{
		{name: "valid", token: prov.sign(t, clientID, time.Hour, admins), status: http.StatusOK},
		{name: "another client", token: prov.sign(t, "kubernetes", time.Hour, admins), status: http.StatusUnauthorized},
		{name: "expired", token: prov.sign(t, clientID, -time.Minute, admins), status: http.StatusUnauthorized},
		{name: "malformed", token: "malformed", status: http.StatusUnauthorized},
		{name: "without allowed group", token: prov.sign(t, clientID, time.Hour, nil), status: http.StatusForbidden},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			res := serve(handler, http.MethodGet, apiPath, bearer(test.token))
			if res.status != test.status {
				t.Fatalf("got status %d, want %d", res.status, test.status)
			}
		})
	}
}

func bearer(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}}
}

func TestRequireEndsContextWithSession(t *testing.T) {
	t.Parallel()

	prov := newProvider(t)
	lifetime := time.Hour
	token := prov.sign(t, clientID, lifetime, nil)

	authenticator, err := auth.New(t.Context(), auth.Config{
		IssuerURL:   prov.server.URL,
		ClientID:    clientID,
		RedirectURL: redirectURL,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	var deadline time.Time

	handler := authenticator.Require(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		deadline, _ = req.Context().Deadline()
	}))

	serve(handler, http.MethodGet, apiPath, bearer(token))

	if remaining := time.Until(deadline); remaining <= 0 || remaining > lifetime {
		t.Fatalf("got deadline in %s, want within %s", remaining, lifetime)
	}
}

func TestLogin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		redirect string
		want     string
	}{
		{name: "local path", redirect: pagePath, want: pagePath},
		{name: "no redirect", redirect: "", want: overview},
		{name: "absolute URL", redirect: "https://evil.test/app/", want: overview},
		{name: "protocol-relative URL", redirect: "//evil.test/app/", want: overview},
		{name: "backslash", redirect: "/\\evil.test", want: overview},
		{name: "relative path", redirect: "app/", want: overview},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			prov := newProvider(t)
			handler := newHandler(t, prov)

			login := auth.LoginPath + "?" + url.Values{auth.RedirectParam: {test.redirect}}.Encode()
			res := serve(handler, http.MethodGet, login, nil)
			state := prov.authorize(t, res.location(), nil)

			callback := callbackPath + "?" + url.Values{paramCode: {authCode}, paramState: {state}}.Encode()

			res = serve(handler, http.MethodGet, callback, nil, cookie(t, res, "up_login_"))
			if res.location() != test.want {
				t.Fatalf("got redirect to %q, want %q", res.location(), test.want)
			}
		})
	}
}

func TestLogout(t *testing.T) {
	t.Parallel()

	prov := newProvider(t)

	res := serve(newHandler(t, prov), http.MethodPost, auth.LogoutPath, nil)
	if res.status != http.StatusSeeOther || res.location() != auth.HomePath {
		t.Fatalf("got %d to %q, want %d to %q",
			res.status, res.location(), http.StatusSeeOther, auth.HomePath)
	}

	if session := cookie(t, res, "up_session"); session.MaxAge >= 0 {
		t.Fatalf("session cookie not cleared: %+v", session)
	}
}

func TestRequirePublicPatterns(t *testing.T) {
	t.Parallel()

	prov := newProvider(t)

	authenticator, err := auth.New(t.Context(), auth.Config{
		IssuerURL:   prov.server.URL,
		ClientID:    clientID,
		RedirectURL: redirectURL,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	handler := authenticator.Require(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		identity, _ := auth.FromContext(req.Context())
		_, _ = io.WriteString(writer, identity.Name)
	}), "/{$}", "/app/static/")
	token := bearer(prov.sign(t, clientID, time.Hour, nil))

	tests := []struct {
		name   string
		path   string
		header http.Header
		status int
		body   string
	}{
		{name: "root anonymously", path: "/", status: http.StatusOK},
		{name: "root signed in", path: "/", header: token, status: http.StatusOK, body: username},
		{name: "below root", path: "/app/", status: http.StatusUnauthorized},
		{name: "subtree", path: "/app/static/app.css", status: http.StatusOK},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			res := serve(handler, http.MethodGet, test.path, test.header)
			if res.status != test.status {
				t.Fatalf("got status %d, want %d", res.status, test.status)
			}

			if test.status == http.StatusOK && res.body != test.body {
				t.Fatalf("got identity %q, want %q", res.body, test.body)
			}
		})
	}
}

// TestCustomPaths signs in with the routes and cookies of another service,
// such as the editor of the website.
func TestCustomPaths(t *testing.T) {
	t.Parallel()

	const target = "/admin/"

	prov := newProvider(t)
	paths := auth.Paths{Login: "/admin/login", Logout: "/admin/logout", Home: "/admin/signin", Target: target}

	authenticator, err := auth.New(t.Context(), auth.Config{
		IssuerURL:    prov.server.URL,
		ClientID:     clientID,
		RedirectURL:  "http://website.test" + target,
		Paths:        paths,
		CookiePrefix: "website_",
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	authenticator.Register(mux)
	mux.HandleFunc("/", func(writer http.ResponseWriter, req *http.Request) {
		identity, _ := auth.FromContext(req.Context())
		_, _ = io.WriteString(writer, identity.Name)
	})

	handler := authenticator.Require(mux, "GET "+paths.Home)
	page := target + "posts/"
	session := signInWithPaths(t, prov, handler, paths, page)

	if res := serve(handler, http.MethodGet, page, nil, session); res.status != http.StatusOK || res.body != username {
		t.Fatalf("signed in: got %d %q, want %d %q", res.status, res.body, http.StatusOK, username)
	}

	upSession := &http.Cookie{
		Name: "up_session", Value: session.Value, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	}
	if res := serve(handler, http.MethodGet, page, nil, upSession); res.status != http.StatusUnauthorized {
		t.Fatalf("cookie of up: got %d, want %d", res.status, http.StatusUnauthorized)
	}

	if res := serve(handler, http.MethodGet, paths.Home, nil); res.status != http.StatusOK {
		t.Fatalf("home: got %d, want %d", res.status, http.StatusOK)
	}

	res := serve(handler, http.MethodPost, paths.Logout, nil)
	if res.status != http.StatusSeeOther || res.location() != paths.Home {
		t.Fatalf("logout: got %d to %q, want %d to %q", res.status, res.location(), http.StatusSeeOther, paths.Home)
	}

	if cleared := cookie(t, res, "website_session"); cleared.MaxAge >= 0 {
		t.Fatalf("session cookie not cleared: %+v", cleared)
	}
}

// signInWithPaths signs in from page with the routes and cookies of
// TestCustomPaths and returns the session cookie.
func signInWithPaths(t *testing.T, prov *provider, handler http.Handler, paths auth.Paths, page string) *http.Cookie {
	t.Helper()

	login := paths.Login + "?" + url.Values{auth.RedirectParam: {page}}.Encode()

	res := serve(handler, http.MethodGet, page, http.Header{headerAccept: {acceptHTML}})
	if res.location() != login {
		t.Fatalf("page: got redirect to %q, want %q", res.location(), login)
	}

	res = serve(handler, http.MethodGet, paths.Login, nil)
	state := prov.authorize(t, res.location(), nil)
	callback := paths.Target + "?" + url.Values{paramCode: {authCode}, paramState: {state}}.Encode()

	res = serve(handler, http.MethodGet, callback, nil, cookie(t, res, "website_login_"))
	if res.status != http.StatusFound || res.location() != paths.Target {
		t.Fatalf("callback: got %d to %q, want %d to %q", res.status, res.location(), http.StatusFound, paths.Target)
	}

	return cookie(t, res, "website_session")
}
