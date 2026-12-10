package whoami

import (
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/clienttest"
)

func TestWhoami(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		token   string
		wantOut []string
		wantErr string
	}{
		{
			name:  "signed in",
			token: clienttest.IDToken,
			wantOut: []string{
				"Server:  prd (http://", "User:    Jane <jane@example.com>\n", "Subject: jane\n",
				"Groups:  org:team\n", "Expires: ", "(in 1h)",
			},
		},
		{name: "revoked token", token: "revoked", wantErr: clienttest.Rejected},
		{name: "without credentials", wantErr: "Hint: Run `up login prd` to sign in."},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			upServer := clienttest.NewUpServer(t, func(token string) bool { return token == clienttest.IDToken })
			sess, _ := clienttest.NewTestSession(t, clienttest.OIDCServer(upServer.URL, clienttest.IssuerURL))

			if test.token != "" {
				creds := client.Credentials{
					Issuer: clienttest.IssuerURL, ClientID: "up", IDToken: test.token,
					Expiry: time.Now().Add(time.Hour),
				}

				err := creds.Save(client.CredentialsPath(sess.ConfigPath, clienttest.ServerName))
				if err != nil {
					t.Fatal(err)
				}
			}

			out, err := run(t, "", "--config", sess.ConfigPath)
			clienttest.AssertError(t, err, test.wantErr)
			clienttest.AssertOutput(t, out, test.wantOut)
		})
	}
}

func TestExpiresIn(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 10, 21, 0, 0, 0, time.UTC)

	tests := []struct {
		name   string
		expiry time.Time
		want   string
	}{
		{name: "hours and minutes", expiry: now.Add(90*time.Minute + 20*time.Second), want: "(in 1h30m)"},
		{name: "whole hours", expiry: now.Add(2 * time.Hour), want: "(in 2h)"},
		{name: "minutes", expiry: now.Add(10 * time.Minute), want: "(in 10m)"},
		{name: "expired", expiry: now.Add(-time.Second), want: "(expired)"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := expiresIn(test.expiry, now)
			clienttest.AssertOutput(t, got, []string{test.expiry.UTC().Format(time.RFC3339), test.want})
		})
	}
}

// run executes the command with args and stdin and returns its output.
func run(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()

	return clienttest.Run(t, RootCommand(), stdin, args...)
}
