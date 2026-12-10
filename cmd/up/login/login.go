// Package login provides `up login`, which signs in to a server.
package login

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/spf13/cobra"
	"golang.org/x/oauth2"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
	"github.com/nicklasfrahm-dev/platform/pkg/discovery"
)

const (
	// loginTimeout bounds the time to sign in with the browser.
	loginTimeout = 5 * time.Minute
	// callbackReadTimeout bounds reading the headers of the redirect back
	// from the issuer.
	callbackReadTimeout = 10 * time.Second
)

var (
	errSignIn  = errors.New("sign in failed")
	errState   = errors.New("sign in returned an unexpected state")
	errNoCode  = errors.New("sign in returned no authorization code")
	errTimeout = errors.New("timed out waiting for the sign in")
)

// RootCommand returns the command that signs in to a server.
func RootCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "login [NAME]",
		Short: "Sign in to a server",
		Long: "Sign in to the server called NAME, or to the one in use. With OIDC, " +
			"the browser opens to sign in with the issuer of the server, unless the " +
			"stored credentials are still accepted. With Exec, the command of the " +
			"server prints the token. Either way, the token is checked against the server.",
		Args: cobra.MaximumNArgs(1),
	}

	path := client.AddConfigFlag(cmd.Flags())

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return newSession(cmd, *path).login(cmd.Context(), cli.FirstArg(args))
	}

	return cmd
}

// login signs in to the server called name, or to the one in use, and
// checks that the server accepts the token.
func (s *session) login(ctx context.Context, name string) error {
	cfg, err := client.LoadConfig(s.ConfigPath)
	if err != nil {
		return err
	}

	entry, err := cfg.Server(name)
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
func (s *session) loginWithOIDC(ctx context.Context, entry client.Server) error {
	// Stored credentials, refreshed if needed, spare the browser.
	token, err := s.BearerToken(ctx, entry)
	if err == nil {
		user, whoamiErr := s.Whoami(ctx, entry, token)
		if whoamiErr == nil {
			style := cli.NewStyler(s.Out)
			_, err = fmt.Fprintf(s.Out, "Already signed in to %s as %s, run %s first to sign in again.\n",
				style.Name(entry.Name), style.Bold(client.DisplayName(user)), style.Command("up logout"))

			return err //nolint:wrapcheck // Writing to the output only fails with it.
		}
	}

	creds, err := s.loginOIDC(ctx, entry)
	if err != nil {
		return err
	}

	user, err := s.Whoami(ctx, entry, creds.IDToken)
	if err != nil {
		return err
	}

	err = creds.Save(client.CredentialsPath(s.ConfigPath, entry.Name))
	if err != nil {
		return err
	}

	style := cli.NewStyler(s.Out)
	_, err = fmt.Fprintln(s.Out, style.Success(
		fmt.Sprintf("Signed in to %s as %s.", style.Name(entry.Name), style.Bold(client.DisplayName(user)))))

	return err //nolint:wrapcheck // Writing to the output only fails with it.
}

// loginExec checks that the server accepts the token printed by the command.
// Nothing is stored, as the command runs for every request.
func (s *session) loginExec(ctx context.Context, entry client.Server) error {
	cmd := entry.Config.Authentication.Exec.Cmd

	token, err := s.ExecToken(ctx, entry.Config.Authentication.Exec)
	if err != nil {
		return err
	}

	user, err := s.Whoami(ctx, entry, token)
	if err != nil {
		return err
	}

	style := cli.NewStyler(s.Out)
	_, err = fmt.Fprintln(s.Out, style.Success(fmt.Sprintf("Signed in to %s as %s with %s.",
		style.Name(entry.Name), style.Bold(client.DisplayName(user)), style.Bold(cmd))))

	return err //nolint:wrapcheck // Writing to the output only fails with it.
}

// loginOIDC signs in with the authorization code flow and PKCE, receiving the
// code on the loopback redirect of the server (RFC 8252).
func (s *session) loginOIDC(ctx context.Context, entry client.Server) (*client.Credentials, error) {
	cfg := entry.Config.Authentication.OIDC
	ctx = oidc.ClientContext(ctx, s.HTTPClient)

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
	callback := &http.Server{
		Handler:           callbackHandler(redirect.Path, state, results),
		ReadHeaderTimeout: callbackReadTimeout,
	}

	for _, listener := range listeners {
		go func() { _ = callback.Serve(listener) }()
	}

	defer func() { _ = callback.Close() }()

	client, err := client.NewOIDCClient(ctx, cfg, redirect.String())
	if err != nil {
		return nil, err
	}

	authURL := client.Config.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oidc.Nonce(nonce))
	style := cli.NewStyler(s.ErrOut)
	_, _ = fmt.Fprintf(s.ErrOut, "Opening the browser to sign in to %s. If it does not open, visit:\n\n  %s\n\n",
		style.Name(entry.Name), style.Link(authURL))
	_ = s.OpenURL(authURL)

	code, err := waitForCode(ctx, results)
	if err != nil {
		return nil, err
	}

	token, err := client.Config.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, fmt.Errorf("failed to exchange authorization code: %w", err)
	}

	return client.Credentials(ctx, token, nonce)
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

// session is the session of the command, which adds its own steps to the
// one of the client.
type session struct {
	*client.Session
}

// newSession returns the session of cmd with the client configuration at
// path.
func newSession(cmd *cobra.Command, path string) *session {
	return &session{Session: client.NewSession(cmd, path)}
}
