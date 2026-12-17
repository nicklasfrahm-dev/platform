// Package auth authenticates users of the web interface and the API with
// OpenID Connect, such as against Dex.
//
// Browsers sign in with the authorization code flow and PKCE, so public
// clients without a secret are supported. The verified ID token becomes the
// session: it is stored in an HTTP-only cookie and verified again on every
// request, which keeps the server stateless and lets sessions survive
// restarts. API clients send the same kind of ID token as a bearer token.
package auth

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/nicklasfrahm-dev/platform/pkg/problem"
	"github.com/nicklasfrahm-dev/platform/pkg/telemetry"
	"golang.org/x/oauth2"
)

const (
	// LoginPath starts the sign in. Its redirect parameter is the local path
	// to return to afterwards.
	LoginPath = "/app/login"
	// LogoutPath ends the session.
	LogoutPath = "/app/logout"
	// HomePath is the landing page, where users end up after signing out or
	// a failed sign in. Its reason parameter explains a failed sign in.
	HomePath = "/"

	// RedirectParam is the query parameter of LoginPath holding the path to
	// return to.
	RedirectParam = "redirect"
	// ReasonParam is the query parameter of HomePath holding why a sign in
	// failed, one of the Reason constants.
	ReasonParam = "reason"
	// ReasonFailed means that the sign in failed.
	ReasonFailed = "failed"
	// ReasonDenied means that the user is not a member of an allowed group.
	ReasonDenied = "denied"

	// DefaultCookiePrefix prefixes the names of the cookies of up.
	DefaultCookiePrefix = "up_"

	sessionCookie     = "session"
	loginCookiePrefix = "login_"
	loginTimeout      = 10 * time.Minute
	// maxCookieSize is the size above which browsers may drop a cookie,
	// which would send users into a sign in loop.
	maxCookieSize = 4000
	defaultTarget = "/app/"
	scopeProfile  = "profile"
	scopeEmail    = "email"
	scopeGroups   = "groups"
	// scopeFederatedID asks Dex for the federated_claims claim, which names
	// the connector and the user ID at the upstream provider.
	scopeFederatedID = "federated:id"
	// githubConnector is the ID of the GitHub connector of Dex. Dex does not
	// emit a picture claim, so the avatar of its users is derived from their
	// GitHub user ID, which unlike the login does not change on renames.
	githubConnector = "github"
	githubAvatarURL = "https://avatars.githubusercontent.com/u/"
	paramCode       = "code"
	paramState      = "state"
	paramError      = "error"
)

var (
	errUnauthenticated = errors.New("authentication required")
	errForbidden       = errors.New("not a member of an allowed group")
	errProvider        = errors.New("identity provider returned an error")
	errLoginExpired    = errors.New("sign in expired or was started elsewhere")
	errNoIDToken       = errors.New("token response contains no ID token")
	errNonce           = errors.New("ID token nonce mismatch")
	errTokenTooLarge   = errors.New("ID token too large for a cookie")
)

// Config configures an Authenticator.
type Config struct {
	// IssuerURL is the OpenID Connect issuer, such as Dex.
	IssuerURL string
	// ClientID is the client registered with the issuer.
	ClientID string
	// RedirectURL is the absolute URL the issuer sends users back to, such
	// as the root of up. Requests to its path that carry an authorization
	// response complete the sign in, all others are served as usual.
	RedirectURL string
	// AllowedGroups restricts access to members of these groups. Any
	// authenticated user is allowed if it is empty.
	AllowedGroups []string
	// Paths are the routes of the sign in, which default to those of up.
	Paths Paths
	// CookiePrefix prefixes the names of the cookies, DefaultCookiePrefix by
	// default. Services sharing a host, such as localhost, need different
	// prefixes to keep their sessions apart.
	CookiePrefix string
}

// Paths are the routes of the sign in. Empty fields fall back to the routes
// of up.
type Paths struct {
	// Login starts the sign in, LoginPath by default.
	Login string
	// Logout ends the session, LogoutPath by default.
	Logout string
	// Home is where users end up after signing out or a failed sign in,
	// HomePath by default. Its ReasonParam explains a failed sign in.
	Home string
	// Target is where users end up after signing in without a redirect,
	// /app/ by default.
	Target string
}

// withDefaults returns the paths with the routes of up for empty fields.
func (p Paths) withDefaults() Paths {
	return Paths{
		Login:  cmp.Or(p.Login, LoginPath),
		Logout: cmp.Or(p.Logout, LogoutPath),
		Home:   cmp.Or(p.Home, HomePath),
		Target: cmp.Or(p.Target, defaultTarget),
	}
}

// Scopes returns the scopes to request, which carry the claims of the
// identity. Groups are only requested if they restrict access.
func (c Config) Scopes() []string {
	scopes := []string{oidc.ScopeOpenID, scopeProfile, scopeEmail, scopeFederatedID}
	if len(c.AllowedGroups) > 0 {
		scopes = append(scopes, scopeGroups)
	}

	return scopes
}

// Identity is an authenticated user.
type Identity struct {
	Subject string
	// Name is the display name, falling back to the username or email.
	Name   string
	Email  string
	Groups []string
	// Picture is the URL of the avatar, or empty if it is unknown.
	Picture string
	// Expiry is the end of the session.
	Expiry time.Time
}

// claims are the claims of an ID token beyond the standard ones.
type claims struct {
	Name              string          `json:"name"`
	PreferredUsername string          `json:"preferred_username"` //nolint:tagliatelle // Standard claim.
	Email             string          `json:"email"`
	Groups            []string        `json:"groups"`
	Picture           string          `json:"picture"`
	Federated         federatedClaims `json:"federated_claims"` //nolint:tagliatelle // Dex claim.
}

// federatedClaims identify the user at the upstream provider of Dex.
type federatedClaims struct {
	ConnectorID string `json:"connector_id"` //nolint:tagliatelle // Dex claim.
	UserID      string `json:"user_id"`      //nolint:tagliatelle // Dex claim.
}

// loginFlow is the state of a sign in between LoginPath and the redirect URL.
type loginFlow struct {
	Verifier string `json:"verifier"`
	Nonce    string `json:"nonce"`
	Redirect string `json:"redirect"`
}

type contextKey struct{}

// WithIdentity returns a context carrying the identity.
func WithIdentity(ctx context.Context, identity Identity) context.Context {
	return context.WithValue(ctx, contextKey{}, identity)
}

// FromContext returns the identity of the authenticated request, if any.
func FromContext(ctx context.Context) (Identity, bool) {
	identity, ok := ctx.Value(contextKey{}).(Identity)

	return identity, ok
}

// Authenticator signs users in and authenticates requests.
type Authenticator struct {
	callbackPath string
	paths        Paths
	cookiePrefix string
	oauth        *oauth2.Config
	verifier     *oidc.IDTokenVerifier
	allowed      []string
	secure       bool
	logger       *slog.Logger
	// client sends the requests to the issuer, such as the code exchange.
	client *http.Client
}

// New discovers the issuer and creates an authenticator. ctx must outlive the
// authenticator, as the signing keys of the issuer are fetched with it.
func New(ctx context.Context, cfg Config, logger *slog.Logger) (*Authenticator, error) {
	redirect, err := url.Parse(cfg.RedirectURL)
	if err != nil {
		return nil, fmt.Errorf("invalid redirect URL: %w", err)
	}

	// Requests to the issuer continue the trace of their request, such as the
	// code exchange of a sign in. Like http.DefaultClient, the client has no
	// timeout, as the contexts of the requests bound them. The signing keys
	// are fetched with ctx, so their requests are not traced.
	client := telemetry.NewHTTPClient(0)
	ctx = oidc.ClientContext(ctx, client)

	provider, err := oidc.NewProvider(ctx, cfg.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("failed to discover issuer: %w", err)
	}

	// Public clients have no secret and identify themselves in the body.
	endpoint := provider.Endpoint()
	endpoint.AuthStyle = oauth2.AuthStyleInParams

	return &Authenticator{
		callbackPath: cmp.Or(redirect.Path, "/"),
		paths:        cfg.Paths.withDefaults(),
		cookiePrefix: cmp.Or(cfg.CookiePrefix, DefaultCookiePrefix),
		oauth: &oauth2.Config{
			ClientID:    cfg.ClientID,
			Endpoint:    endpoint,
			RedirectURL: cfg.RedirectURL,
			Scopes:      cfg.Scopes(),
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
		allowed:  cfg.AllowedGroups,
		secure:   redirect.Scheme == "https",
		logger:   logger,
		client:   client,
	}, nil
}

// Register registers the sign in and sign out routes on mux.
func (a *Authenticator) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET "+a.paths.Login, a.login)
	mux.HandleFunc("POST "+a.paths.Logout, a.logout)
}

// Require only passes authenticated requests to next. Requests matching one
// of the public ServeMux patterns, such as "/{$}" or "/app/static/", and the
// sign in and sign out routes pass without authentication, but still carry
// the identity if the user is signed in. Authorization responses sent to the
// redirect URL complete the sign in.
//
// Browsers navigating to a page are sent to sign in, all other requests are
// rejected. The context of authenticated requests carries the identity and
// ends with the session, which also ends long-lived event streams.
func (a *Authenticator) Require(next http.Handler, public ...string) http.Handler {
	publicMux := http.NewServeMux()
	for _, pattern := range slices.Concat(public, []string{a.paths.Login, a.paths.Logout}) {
		publicMux.Handle(pattern, next)
	}

	return http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		if a.isCallback(req) {
			a.complete(writer, req)

			return
		}

		identity, err := a.authenticate(req)

		if _, pattern := publicMux.Handler(req); pattern != "" {
			if err == nil {
				req = req.WithContext(WithIdentity(req.Context(), identity))
			}

			next.ServeHTTP(writer, req)

			return
		}

		if err != nil {
			a.reject(writer, req, err)

			return
		}

		ctx, cancel := context.WithDeadline(WithIdentity(req.Context(), identity), identity.Expiry)
		defer cancel()

		next.ServeHTTP(writer, req.WithContext(ctx))
	})
}

// authenticate verifies the bearer token or, without one, the session cookie.
func (a *Authenticator) authenticate(req *http.Request) (Identity, error) {
	raw, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	if !ok {
		cookie, err := req.Cookie(a.cookiePrefix + sessionCookie)
		if err != nil {
			return Identity{}, errUnauthenticated
		}

		raw = cookie.Value
	}

	token, err := a.verifier.Verify(req.Context(), raw)
	if err != nil {
		return Identity{}, fmt.Errorf("%w: %w", errUnauthenticated, err)
	}

	return a.identity(token)
}

// identity reads the identity from a verified ID token and checks that it is
// allowed in.
func (a *Authenticator) identity(token *oidc.IDToken) (Identity, error) {
	var extra claims

	err := token.Claims(&extra)
	if err != nil {
		return Identity{}, fmt.Errorf("failed to parse claims: %w", err)
	}

	identity := Identity{
		Subject: token.Subject,
		Name:    cmp.Or(extra.Name, extra.PreferredUsername, extra.Email, token.Subject),
		Email:   extra.Email,
		Groups:  extra.Groups,
		Picture: picture(extra),
		Expiry:  token.Expiry,
	}

	if len(a.allowed) > 0 && !slices.ContainsFunc(identity.Groups, func(group string) bool {
		return slices.Contains(a.allowed, group)
	}) {
		return Identity{}, errForbidden
	}

	return identity, nil
}

// picture returns the URL of the avatar: the picture claim if the issuer
// sends one, the GitHub avatar for users of the GitHub connector of Dex, and
// empty otherwise.
func picture(extra claims) string {
	if extra.Picture != "" {
		return extra.Picture
	}

	if extra.Federated.ConnectorID == githubConnector && extra.Federated.UserID != "" {
		return githubAvatarURL + url.PathEscape(extra.Federated.UserID)
	}

	return ""
}

// reject sends browsers navigating to a page to sign in, or tells them that
// they are denied, and answers all other requests with a problem.
func (a *Authenticator) reject(writer http.ResponseWriter, req *http.Request, err error) {
	navigation := req.Method == http.MethodGet && strings.Contains(req.Header.Get("Accept"), "text/html")
	forbidden := errors.Is(err, errForbidden)

	switch {
	case navigation && forbidden:
		http.Redirect(writer, req, a.homeWithReason(ReasonDenied), http.StatusFound)
	case navigation:
		target := a.paths.Login + "?" + url.Values{RedirectParam: {req.URL.RequestURI()}}.Encode()
		http.Redirect(writer, req, target, http.StatusFound)
	case forbidden:
		problem.Write(writer, http.StatusForbidden, err.Error())
	default:
		writer.Header().Set("WWW-Authenticate", "Bearer")
		problem.Write(writer, http.StatusUnauthorized, errUnauthenticated.Error())
	}
}

// login redirects to the issuer. The verifier, nonce and redirect are kept in
// a cookie named after the state, so that concurrent sign ins do not clash.
func (a *Authenticator) login(writer http.ResponseWriter, req *http.Request) {
	state := rand.Text()
	flow := loginFlow{
		Verifier: oauth2.GenerateVerifier(),
		Nonce:    rand.Text(),
		Redirect: localPath(req.URL.Query().Get(RedirectParam), a.paths.Target),
	}

	value, err := json.Marshal(flow)
	if err != nil {
		problem.InternalError(writer, req, err)

		return
	}

	a.setCookie(writer, a.cookiePrefix+loginCookiePrefix+state, base64.RawURLEncoding.EncodeToString(value),
		a.callbackPath, loginTimeout)

	target := a.oauth.AuthCodeURL(state, oidc.Nonce(flow.Nonce), oauth2.S256ChallengeOption(flow.Verifier))
	http.Redirect(writer, req, target, http.StatusFound)
}

// isCallback reports whether req is an authorization response of the issuer.
func (a *Authenticator) isCallback(req *http.Request) bool {
	query := req.URL.Query()

	return req.Method == http.MethodGet && req.URL.Path == a.callbackPath &&
		(query.Has(paramCode) || query.Has(paramState) || query.Has(paramError))
}

// complete exchanges the authorization code for an ID token and stores it as
// the session.
func (a *Authenticator) complete(writer http.ResponseWriter, req *http.Request) {
	signedIn, err := a.exchange(writer, req)
	if err != nil {
		reason := ReasonFailed
		if errors.Is(err, errForbidden) {
			reason = ReasonDenied
		}

		a.logger.WarnContext(req.Context(), "Failed to sign in", slog.Any("error", err))
		http.Redirect(writer, req, a.homeWithReason(reason), http.StatusFound)

		return
	}

	a.setCookie(writer, a.cookiePrefix+sessionCookie, signedIn.token, "/", time.Until(signedIn.expiry))
	http.Redirect(writer, req, signedIn.redirect, http.StatusFound)
}

// session is the outcome of a successful sign in.
type session struct {
	token    string
	expiry   time.Time
	redirect string
}

// exchange completes the sign in and returns the raw ID token.
func (a *Authenticator) exchange(writer http.ResponseWriter, req *http.Request) (session, error) {
	query := req.URL.Query()
	if code := query.Get(paramError); code != "" {
		return session{}, fmt.Errorf("%w: %s: %s", errProvider, code, query.Get("error_description"))
	}

	flow, err := a.takeFlow(writer, req, query.Get(paramState))
	if err != nil {
		return session{}, err
	}

	ctx := context.WithValue(req.Context(), oauth2.HTTPClient, a.client)

	token, err := a.oauth.Exchange(ctx, query.Get(paramCode), oauth2.VerifierOption(flow.Verifier))
	if err != nil {
		return session{}, fmt.Errorf("failed to exchange code: %w", err)
	}

	raw, ok := token.Extra("id_token").(string)
	if !ok {
		return session{}, errNoIDToken
	}

	if len(raw) > maxCookieSize {
		return session{}, fmt.Errorf("%w: %d bytes", errTokenTooLarge, len(raw))
	}

	idToken, err := a.verifier.Verify(req.Context(), raw)
	if err != nil {
		return session{}, fmt.Errorf("failed to verify ID token: %w", err)
	}

	if idToken.Nonce != flow.Nonce {
		return session{}, errNonce
	}

	_, err = a.identity(idToken)
	if err != nil {
		return session{}, err
	}

	return session{token: raw, expiry: idToken.Expiry, redirect: flow.Redirect}, nil
}

// takeFlow reads and clears the cookie of the sign in with the given state.
func (a *Authenticator) takeFlow(writer http.ResponseWriter, req *http.Request, state string) (loginFlow, error) {
	cookie, err := req.Cookie(a.cookiePrefix + loginCookiePrefix + state)
	if state == "" || err != nil {
		return loginFlow{}, errLoginExpired
	}

	a.setCookie(writer, cookie.Name, "", a.callbackPath, 0)

	value, err := base64.RawURLEncoding.DecodeString(cookie.Value)
	if err != nil {
		return loginFlow{}, fmt.Errorf("%w: %w", errLoginExpired, err)
	}

	var flow loginFlow

	err = json.Unmarshal(value, &flow)
	if err != nil {
		return loginFlow{}, fmt.Errorf("%w: %w", errLoginExpired, err)
	}

	return flow, nil
}

// logout clears the session. The issuer's session is left alone, so signing
// in again may not ask for credentials.
func (a *Authenticator) logout(writer http.ResponseWriter, req *http.Request) {
	a.setCookie(writer, a.cookiePrefix+sessionCookie, "", "/", 0)
	http.Redirect(writer, req, a.paths.Home, http.StatusSeeOther)
}

// homeWithReason returns the landing page explaining why a sign in failed.
func (a *Authenticator) homeWithReason(reason string) string {
	return a.paths.Home + "?" + url.Values{ReasonParam: {reason}}.Encode()
}

// setCookie sets a cookie for maxAge, or deletes it if maxAge is not positive.
// The cookie cannot be read by scripts, is only sent on requests from this
// site and, unless up runs on plain HTTP for local development, only over
// HTTPS.
func (a *Authenticator) setCookie(writer http.ResponseWriter, name, value, path string, maxAge time.Duration) {
	seconds := int(maxAge.Seconds())
	if seconds <= 0 {
		seconds = -1
	}

	//nolint:gosec // Secure is only unset if the redirect URL is plain HTTP.
	http.SetCookie(writer, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     path,
		MaxAge:   seconds,
		HttpOnly: true,
		Secure:   a.secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// localPath returns target if it is a path on this server, which prevents
// open redirects, and fallback otherwise.
func localPath(target, fallback string) string {
	parsed, err := url.Parse(target)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" ||
		!strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") || strings.Contains(target, "\\") {
		return fallback
	}

	return target
}
