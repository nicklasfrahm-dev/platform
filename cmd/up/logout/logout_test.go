package logout

import (
	"testing"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/clienttest"
)

func TestLogout(t *testing.T) {
	t.Parallel()

	sess, _ := clienttest.NewTestSession(t, clienttest.OIDCServer("http://127.0.0.1:1", "https://auth.example.com"))

	err := (&client.Credentials{IDToken: "token"}).Save(client.CredentialsPath(sess.ConfigPath, clienttest.ServerName))
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{`Signed out of "prd".`, `Not signed in to "prd".`} {
		out, err := run(t, "", "--config", sess.ConfigPath)
		if err != nil {
			t.Fatal(err)
		}

		if out != want+"\n" {
			t.Fatalf("got %q, want %q", out, want)
		}
	}

	_, err = run(t, "", "--config", sess.ConfigPath, "bogus")
	clienttest.AssertError(t, err, `unknown server "bogus"`)
}

// run executes the command with args and stdin and returns its output.
func run(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()

	return clienttest.Run(t, RootCommand(), stdin, args...)
}
