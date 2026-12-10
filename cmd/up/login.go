package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/cli/browser"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/spf13/cobra"
	"golang.org/x/oauth2"

	"github.com/nicklasfrahm-dev/platform/pkg/discovery"
)

const (
	// loginTimeout bounds the time to sign in with the browser.
	loginTimeout = 5 * time.Minute
	// scopeOfflineAccess asks for a refresh token.
	scopeOfflineAccess = "offline_access"
)

var (
	errSignIn    = errors.New("sign in failed")
	errState     = errors.New("sign in returned an unexpected state")
	errNoCode    = errors.New("sign in returned no authorization code")
	errNoIDToken = errors.New("issuer returned no ID token")
	errNonce     = errors.New("ID token has an unexpected nonce")
	errTimeout   = errors.New("timed out waiting for the sign in")
)

// newLoginCommand returns the command that signs in to a server.
func newLoginCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "login [NAME]",
		Short: "Sign in to a server",
		Long: "Sign in to the server called NAME, or to the one in use. With OIDC, " +
			"the browser opens to sign in with the issuer of the server, unless the " +
			"stored credentials are still accepted. With Exec, the command of the " +
			"server prints the token. Either way, the token is checked against the server.",
		Args: cobra.MaximumNArgs(1),
	}

	path := addConfigFlag(cmd.Flags())

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return newSession(cmd, *path).login(cmd.Context(), firstArg(args))
	}

	return cmd
}

// newLogoutCommand returns the command that deletes the credentials of a
// server.
func newLogoutCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "logout [NAME]",
		Short: "Sign out of a server",
		Long:  "Delete the stored credentials of the server called NAME, or of the one in use.",
		Args:  cobra.MaximumNArgs(1),
	}

	path := addConfigFlag(cmd.Flags())

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return newSession(cmd, *path).logout(firstArg(args))
	}

	return cmd
}

// newSession returns the session of a client command.
func newSession(cmd *cobra.Command, configPath string) *session {
	return &session{
		configPath: configPath,
		stdin:      cmd.InOrStdin(),
		out:        cmd.OutOrStdout(),
		errOut:     cmd.ErrOrStderr(),
		openURL:    openBrowser(),
		httpClient: http.DefaultClient,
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

// firstArg returns the first argument, or "" without one.
func firstArg(args []string) string {
	if len(args) == 0 {
		return ""
	}

	return args[0]
}

// login signs in to the server called name, or to the one in use, and
// checks that the server accepts the token.
func (s *session) login(ctx context.Context, name string) error {
	cfg, err := loadClientConfig(s.configPath)
	if err != nil {
		return err
	}

	entry, err := cfg.server(name)
	if err != nil {
		return err
	}

	err = entry.Config.Validate()
	if err != nil {
		return fmt.Errorf("invalid configuration of server %q: %w", entry.Name, err)
	}

	if entry.Config.Authentication.Type == discovery.AuthenticationExec {
		return s.loginExec(ctx, entry)
	}

	return s.loginWithOIDC(ctx, entry)
}

// loginWithOIDC signs in with the browser unless the stored credentials are
// still accepted, and stores the new credentials once the server accepts them.
func (s *session) loginWithOIDC(ctx context.Context, entry server) error {
	// Stored credentials, refreshed if needed, spare the browser.
	token, err := s.bearerToken(ctx, entry)
	if err == nil {
		user, whoamiErr := s.whoami(ctx, entry, token)
		if whoamiErr == nil {
			style := newStyler(s.out)
			_, err = fmt.Fprintf(s.out, "Already signed in to %s as %s, run %s first to sign in again.\n",
				style.name(entry.Name), style.bold(displayName(user)), style.command("up logout"))

			return err //nolint:wrapcheck // Writing to the output only fails with it.
		}
	}

	creds, err := s.loginOIDC(ctx, entry)
	if err != nil {
		return err
	}

	user, err := s.whoami(ctx, entry, creds.IDToken)
	if err != nil {
		return err
	}

	err = creds.save(credentialsPath(s.configPath, entry.Name))
	if err != nil {
		return err
	}

	style := newStyler(s.out)
	_, err = fmt.Fprintln(s.out, style.success(
		fmt.Sprintf("Signed in to %s as %s.", style.name(entry.Name), style.bold(displayName(user)))))

	return err //nolint:wrapcheck // Writing to the output only fails with it.
}

// loginExec checks that the server accepts the token printed by the command.
// Nothing is stored, as the command runs for every request.
func (s *session) loginExec(ctx context.Context, entry server) error {
	cmd := entry.Config.Authentication.Exec.Cmd

	token, err := s.execToken(ctx, entry.Config.Authentication.Exec)
	if err != nil {
		return err
	}

	user, err := s.whoami(ctx, entry, token)
	if err != nil {
		return err
	}

	style := newStyler(s.out)
	_, err = fmt.Fprintln(s.out, style.success(fmt.Sprintf("Signed in to %s as %s with %s.",
		style.name(entry.Name), style.bold(displayName(user)), style.bold(cmd))))

	return err //nolint:wrapcheck // Writing to the output only fails with it.
}

// logout deletes the credentials of the server called name, or of the one in
// use.
func (s *session) logout(name string) error {
	cfg, err := loadClientConfig(s.configPath)
	if err != nil {
		return err
	}

	entry, err := cfg.server(name)
	if err != nil {
		return err
	}

	err = os.Remove(credentialsPath(s.configPath, entry.Name))
	if errors.Is(err, os.ErrNotExist) {
		_, err = fmt.Fprintf(s.out, "Not signed in to %s.\n", newStyler(s.out).name(entry.Name))

		return err //nolint:wrapcheck // Writing to the output only fails with it.
	}

	if err != nil {
		return fmt.Errorf("failed to delete credentials: %w", err)
	}

	style := newStyler(s.out)
	_, err = fmt.Fprintln(s.out, style.success("Signed out of "+style.name(entry.Name)+"."))

	return err //nolint:wrapcheck // Writing to the output only fails with it.
}

// loginOIDC signs in with the authorization code flow and PKCE, receiving the
// code on the loopback redirect of the server (RFC 8252).
func (s *session) loginOIDC(ctx context.Context, entry server) (*credentials, error) {
	cfg := entry.Config.Authentication.OIDC
	ctx = oidc.ClientContext(ctx, s.httpClient)

	redirect, err := discovery.ParseLoopbackURL(cfg.RedirectURL)
	if err != nil {
		return nil, err //nolint:wrapcheck // The error names the field.
	}

	listeners, err := listenLoopback(ctx, redirect)
	if err != nil {
		return nil, err
	}

	// Port 0 picks a free port, which issuers may accept for loopback
	// redirects, while all other redirects must match exactly.
	if redirect.Port() == "0" {
		redirect.Host = net.JoinHostPort(redirect.Hostname(), listenerPort(listeners[0]))
	}

	state, nonce, verifier := rand.Text(), rand.Text(), oauth2.GenerateVerifier()
	results := make(chan callbackResult, 1)

	// Closing the server closes all of its listeners.
	callback := &http.Server{Handler: callbackHandler(redirect.Path, state, results), ReadHeaderTimeout: readTimeout}

	for _, listener := range listeners {
		go func() { _ = callback.Serve(listener) }()
	}

	defer func() { _ = callback.Close() }()

	client, err := newOIDCClient(ctx, cfg, redirect.String())
	if err != nil {
		return nil, err
	}

	authURL := client.config.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oidc.Nonce(nonce))
	style := newStyler(s.errOut)
	_, _ = fmt.Fprintf(s.errOut, "Opening the browser to sign in to %s. If it does not open, visit:\n\n  %s\n\n",
		style.name(entry.Name), style.link(authURL))
	_ = s.openURL(authURL)

	code, err := waitForCode(ctx, results)
	if err != nil {
		return nil, err
	}

	token, err := client.config.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, fmt.Errorf("failed to exchange authorization code: %w", err)
	}

	return client.credentials(ctx, token, nonce)
}

// listenLoopback listens on the host and port of redirect. Browsers resolve
// localhost to the IPv4 or the IPv6 loopback address, so for localhost it
// listens on both with the same port, or only on IPv4 without IPv6.
func listenLoopback(ctx context.Context, redirect *url.URL) ([]net.Listener, error) {
	var listenConfig net.ListenConfig

	if redirect.Hostname() != "localhost" {
		listener, err := listenConfig.Listen(ctx, "tcp", redirect.Host)
		if err != nil {
			return nil, fmt.Errorf("failed to listen on the redirect %s: %w", redirect, err)
		}

		return []net.Listener{listener}, nil
	}

	ipv4, err := listenConfig.Listen(ctx, "tcp4", net.JoinHostPort("127.0.0.1", redirect.Port()))
	if err != nil {
		return nil, fmt.Errorf("failed to listen on the redirect %s: %w", redirect, err)
	}

	// The port of IPv4 is used, as port 0 picks one.
	ipv6, err := listenConfig.Listen(ctx, "tcp6", net.JoinHostPort("::1", listenerPort(ipv4)))
	if err != nil {
		return []net.Listener{ipv4}, nil //nolint:nilerr // Hosts without IPv6 only listen on IPv4.
	}

	return []net.Listener{ipv4, ipv6}, nil
}

// listenerPort returns the port that listener listens on.
func listenerPort(listener net.Listener) string {
	return strconv.Itoa(listener.Addr().(*net.TCPAddr).Port) //nolint:forcetypeassert // Listening on TCP.
}

// waitForCode waits for the authorization code of the callback.
func waitForCode(ctx context.Context, results <-chan callbackResult) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()

	select {
	case result := <-results:
		return result.code, result.err
	case <-ctx.Done():
		return "", fmt.Errorf("%w: %w", errTimeout, ctx.Err())
	}
}

// callbackResult is the outcome of the redirect back from the issuer.
type callbackResult struct {
	code string
	err  error
}

// callbackHandler receives the authorization response on path and sends the
// first one to results.
func callbackHandler(path, state string, results chan<- callbackResult) http.Handler {
	if path == "" {
		path = "/"
	}

	return http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != path {
			http.NotFound(writer, req)

			return
		}

		query := req.URL.Query()
		result := callbackResult{code: query.Get("code")}

		switch {
		case query.Get("error") != "":
			result.err = fmt.Errorf("%w: %s: %s", errSignIn, query.Get("error"), query.Get("error_description"))
		case query.Get("state") != state:
			result.err = errState
		case result.code == "":
			result.err = errNoCode
		}

		if result.err != nil {
			http.Error(writer, "Signing in to up failed, see the terminal.", http.StatusBadRequest)
		} else {
			_, _ = io.WriteString(writer, "Signed in to up. You can close this window.\n")
		}

		select {
		case results <- result:
		default:
		}
	})
}

// oidcClient signs in with the issuer of a server.
type oidcClient struct {
	issuer   string
	config   oauth2.Config
	verifier *oidc.IDTokenVerifier
}

// newOIDCClient discovers the issuer of cfg. ctx carries the HTTP client.
func newOIDCClient(ctx context.Context, cfg *discovery.OIDC, redirectURL string) (*oidcClient, error) {
	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("failed to discover issuer %s: %w", cfg.Issuer, err)
	}

	// Public clients have no secret and identify themselves in the body.
	endpoint := provider.Endpoint()
	endpoint.AuthStyle = oauth2.AuthStyleInParams

	return &oidcClient{
		issuer: cfg.Issuer,
		config: oauth2.Config{
			ClientID:    cfg.ClientID,
			Endpoint:    endpoint,
			RedirectURL: redirectURL,
			Scopes:      clientScopes(cfg.Scopes),
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
	}, nil
}

// clientScopes returns the scopes of the server plus openid, which every
// OIDC request needs, and offline_access for a refresh token.
func clientScopes(scopes []string) []string {
	scopes = slices.Clone(scopes)

	for _, scope := range []string{oidc.ScopeOpenID, scopeOfflineAccess} {
		if !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}

	return scopes
}

// credentials verifies the ID token of token and returns the credentials.
// nonce is checked unless it is empty, as refreshed ID tokens carry none.
func (c *oidcClient) credentials(ctx context.Context, token *oauth2.Token, nonce string) (*credentials, error) {
	raw, _ := token.Extra("id_token").(string)
	if raw == "" {
		return nil, errNoIDToken
	}

	idToken, err := c.verifier.Verify(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("failed to verify ID token: %w", err)
	}

	if nonce != "" && idToken.Nonce != nonce {
		return nil, errNonce
	}

	return &credentials{
		Issuer:       c.issuer,
		ClientID:     c.config.ClientID,
		IDToken:      raw,
		RefreshToken: token.RefreshToken,
		Expiry:       idToken.Expiry,
	}, nil
}
