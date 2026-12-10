package client_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/clienttest"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/identity"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

func TestBearerTokenOIDC(t *testing.T) {
	t.Parallel()

	issuer := clienttest.NewIssuer(t)
	valid := func(expiry time.Time, refresh string) *client.Credentials {
		return &client.Credentials{
			Issuer: issuer.URL, ClientID: "up", IDToken: clienttest.IDToken, RefreshToken: refresh, Expiry: expiry,
		}
	}

	tests := []bearerTokenCase{
		{name: "valid token", creds: valid(time.Now().Add(time.Hour), ""), wantToken: clienttest.IDToken},
		{
			name:       "expired token is refreshed",
			creds:      valid(time.Now().Add(-time.Hour), clienttest.RefreshToken),
			wantIssued: true,
		},
		{
			name:    "expired token without refresh token",
			creds:   valid(time.Now(), ""),
			wantErr: "Hint: Run `up login prd` to sign in.",
		},
		{
			name:    "token of another issuer",
			creds:   &client.Credentials{Issuer: "https://other.example.com", ClientID: "up", IDToken: clienttest.IDToken},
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
	creds      *client.Credentials
	wantIssued bool
	wantToken  string
	wantErr    string
}

func (test bearerTokenCase) run(t *testing.T, issuer *clienttest.Issuer) {
	t.Helper()

	entry := clienttest.OIDCServer("http://127.0.0.1:1", issuer.URL)
	sess, _ := clienttest.NewTestSession(t, entry)
	path := client.CredentialsPath(sess.ConfigPath, clienttest.ServerName)

	if test.creds != nil {
		err := test.creds.Save(path)
		if err != nil {
			t.Fatal(err)
		}
	}

	token, err := sess.BearerToken(t.Context(), entry)
	clienttest.AssertError(t, err, test.wantErr)

	if !test.wantIssued {
		if token != test.wantToken {
			t.Fatalf("got token %q, want %q", token, test.wantToken)
		}

		return
	}

	saved, err := client.LoadCredentials(path)
	if err != nil {
		t.Fatal(err)
	}

	if !issuer.Accepts(token) || saved.IDToken != token || saved.RefreshToken != clienttest.RefreshToken {
		t.Fatalf("got token %q and credentials %+v, want a refreshed token", token, saved)
	}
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

	sess := &client.Session{HTTPClient: http.DefaultClient}

	httpClient, err := sess.BearerClient(client.Server{Name: clienttest.ServerName, URL: upServer.URL}, "secret")
	if err != nil {
		t.Fatal(err)
	}

	resp, err := httpClient.Get(upServer.URL) //nolint:noctx // The test bounds the time.
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if got := []string{<-headers, <-headers}; !slices.Equal(got, []string{"Bearer secret", ""}) {
		t.Fatalf("got headers %q, want the token only for the server", got)
	}
}

func TestDisplayName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, user, email, subject, want string
	}{
		{name: "name and email", user: "Jane", email: clienttest.Email, want: "Jane <" + clienttest.Email + ">"},
		{name: "name is the email", user: clienttest.Email, email: clienttest.Email, want: clienttest.Email},
		{name: "name only", user: "bot", want: "bot"},
		{name: "email only", email: clienttest.Email, want: clienttest.Email},
		{name: "subject only", subject: "abc", want: "abc"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			user := identity.Identity{
				Metadata: meta.ObjectMeta{Name: test.subject},
				Status:   identity.IdentityStatus{Name: test.user, Email: test.email},
			}

			if got := client.DisplayName(user); got != test.want {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}
