package cluster

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/clienttest"
)

func TestClusterList(t *testing.T) {
	t.Parallel()

	rows := []string{
		"NAME ENDPOINT NODES KUBERNETES TALOS OIDC",
		"cph02 https://cph02.example.com:6443 0 yes",
		"cph99 https://10.0.20.50:6443 0 no",
		"hel01 https://hel01.example.com:6443 0 yes",
	}

	tests := []struct {
		name      string
		command   string
		signedOut bool
		wantRows  []string
		wantErr   string
	}{
		{name: "clusters", command: "list", wantRows: rows},
		{name: "alias", command: "ls", wantRows: rows},
		{name: "signed out", command: "ls", signedOut: true, wantErr: "Run `up login prd` to sign in."},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			sess, _ := clienttest.NewTestSession(t, clienttest.OIDCServer(newClusterServer(t).URL, clienttest.IssuerURL))

			if !test.signedOut {
				creds := client.Credentials{
					Issuer: clienttest.IssuerURL, ClientID: "up", IDToken: clienttest.IDToken,
					Expiry: time.Now().Add(time.Hour),
				}

				err := creds.Save(client.CredentialsPath(sess.ConfigPath, clienttest.ServerName))
				if err != nil {
					t.Fatal(err)
				}
			}

			out, err := run(t, "", test.command, "--config", sess.ConfigPath)
			clienttest.AssertError(t, err, test.wantErr)

			if test.wantErr != "" {
				return
			}

			var got []string
			for line := range strings.Lines(out) {
				got = append(got, strings.Join(strings.Fields(line), " "))
			}

			if !slices.Equal(got, test.wantRows) {
				t.Fatalf("got rows %q, want %q", got, test.wantRows)
			}
		})
	}
}
