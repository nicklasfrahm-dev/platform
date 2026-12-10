package login

import (
	"net"
	"net/url"
	"os"
	"slices"
	"testing"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/clienttest"
	"github.com/nicklasfrahm-dev/platform/pkg/discovery"
)

func TestLoginOIDC(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		state   string
		reject  bool
		wantErr string
	}{
		{name: "signed in"},
		{name: "rejected by the server", reject: true, wantErr: clienttest.Rejected},
		{name: "unexpected state", state: "forged", wantErr: "unexpected state"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			issuer := clienttest.NewIssuer(t)
			issuer.State = test.state
			upServer := clienttest.NewUpServer(t, func(token string) bool { return !test.reject && issuer.Accepts(token) })
			sess, out := clienttest.NewTestSession(t, clienttest.OIDCServer(upServer.URL, issuer.URL))

			err := (&session{Session: sess}).login(t.Context(), "")
			clienttest.AssertError(t, err, test.wantErr)

			creds, loadErr := client.LoadCredentials(client.CredentialsPath(sess.ConfigPath, clienttest.ServerName))
			if loadErr != nil {
				t.Fatal(loadErr)
			}

			if test.wantErr != "" {
				if creds != nil {
					t.Fatalf("got credentials %+v, want none to be saved", creds)
				}

				return
			}

			clienttest.AssertOutput(t, out.String(), []string{"visit:", `Signed in to "prd" as Jane <jane@example.com>.`})
			clienttest.AssertPrivate(t, client.CredentialsPath(sess.ConfigPath, clienttest.ServerName))

			if !issuer.Accepts(creds.IDToken) || creds.RefreshToken != clienttest.RefreshToken || creds.Issuer != issuer.URL {
				t.Fatalf("got credentials %+v, want the issued tokens", creds)
			}
		})
	}
}

func TestLoginReusesCredentials(t *testing.T) {
	t.Parallel()

	issuer := clienttest.NewIssuer(t)
	upServer := clienttest.NewUpServer(t, issuer.Accepts)
	sess, out := clienttest.NewTestSession(t, clienttest.OIDCServer(upServer.URL, issuer.URL))

	err := (&session{Session: sess}).login(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}

	sess.OpenURL = func(string) error {
		t.Error("opened the browser, want the stored credentials to be reused")

		return nil
	}

	out.Reset()

	err = (&session{Session: sess}).login(t.Context(), clienttest.ServerName)
	if err != nil {
		t.Fatal(err)
	}

	clienttest.AssertOutput(t, out.String(), []string{`Already signed in to "prd"`})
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
			exec:    discovery.Exec{Cmd: clienttest.EchoCmd, Args: []string{"  exec-token  "}},
			wantOut: `Signed in to "prd" as Jane <jane@example.com> with echo.`,
		},
		{name: "no token printed", exec: discovery.Exec{Cmd: "true"}, wantErr: "printed no token"},
		{
			name:    "arguments are not run by a shell",
			exec:    discovery.Exec{Cmd: clienttest.EchoCmd, Args: []string{"$(id)"}},
			wantErr: clienttest.Rejected,
		},
		{
			name:    "rejected by the server",
			exec:    discovery.Exec{Cmd: clienttest.EchoCmd, Args: []string{"bad"}},
			wantErr: "rejected",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			upServer := clienttest.NewUpServer(t, func(token string) bool { return token == "exec-token" })
			sess, out := clienttest.NewTestSession(t, client.Server{
				Name: clienttest.ServerName,
				URL:  upServer.URL,
				Config: discovery.ClientConfigurationSpec{Authentication: discovery.Authentication{
					Type: discovery.AuthenticationExec, Exec: &test.exec,
				}},
			})

			err := (&session{Session: sess}).login(t.Context(), "")
			clienttest.AssertError(t, err, test.wantErr)
			clienttest.AssertOutput(t, out.String(), []string{test.wantOut})

			_, statErr := os.Stat(client.CredentialsPath(sess.ConfigPath, clienttest.ServerName))
			if !os.IsNotExist(statErr) {
				t.Fatalf("got %v, want no credentials for Exec", statErr)
			}
		})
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
