package discovery_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/discovery"
)

const (
	// testIssuer is the OpenID Connect issuer served to the clients.
	testIssuer = "https://auth.example.com"
	// testRedirect is the loopback redirect of the clients.
	testRedirect = "http://localhost:18080/callback"
	// wantLoopback is the error of redirects off the loopback interface.
	wantLoopback = "loopback"
)

func TestParseServerURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr string
	}{
		{name: "https by default", raw: "up.example.com", want: "https://up.example.com"},
		{name: "http is kept", raw: "http://localhost:8080/", want: "http://localhost:8080"},
		{name: "default https port", raw: "https://up.example.com:443", want: "https://up.example.com"},
		{name: "default http port", raw: "http://[::1]:80/", want: "http://[::1]"},
		{name: "other port of the scheme", raw: "http://localhost:443", want: "http://localhost:443"},
		{name: "path is kept", raw: " https://example.com/up/?x=1#y ", want: "https://example.com/up"},
		{name: "other scheme", raw: "ftp://example.com", wantErr: "http or https"},
		{name: "no host", raw: "https://", wantErr: "must have a host"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := discovery.ParseServerURL(test.raw)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("got error %v, want %q", err, test.wantErr)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if got.String() != test.want {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestFetch(t *testing.T) {
	t.Parallel()

	valid := discovery.New("v1.2.3", discovery.ClientConfigurationSpec{
		Authentication: discovery.Authentication{
			Type: discovery.AuthenticationOIDC,
			OIDC: &discovery.OIDC{
				Issuer:      testIssuer,
				ClientID:    "up",
				Scopes:      []string{"openid"},
				RedirectURL: testRedirect,
			},
		},
	})
	wrongKind := valid
	wrongKind.Kind = "Machine"

	tests := []struct {
		name    string
		handler http.Handler
		wantErr string
	}{
		{name: "valid document", handler: discovery.Handler(valid)},
		{
			name:    "incomplete document",
			handler: discovery.Handler(discovery.New("v1.2.3", discovery.ClientConfigurationSpec{})),
			wantErr: "unknown authentication type",
		},
		{
			name:    "other resource",
			handler: discovery.Handler(wrongKind),
			wantErr: "unexpected resource up.nicklasfrahm.dev/v1 Machine",
		},
		{name: "not found", handler: http.NotFoundHandler(), wantErr: "404"},
		{
			name: "invalid JSON",
			handler: http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				_, _ = writer.Write([]byte("<html>"))
			}),
			wantErr: "failed to decode",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := fetchFrom(t, test.handler)
			assertError(t, err, test.wantErr)

			if test.wantErr == "" && !reflect.DeepEqual(got, valid) {
				t.Fatalf("got %+v, want %+v", got, valid)
			}
		})
	}
}

// fetchFrom fetches the client configuration served by handler below a path
// prefix.
func fetchFrom(t *testing.T, handler http.Handler) (discovery.ClientConfiguration, error) {
	t.Helper()

	mux := http.NewServeMux()
	mux.Handle("GET /prefix"+discovery.Path, handler)

	server := httptest.NewServer(mux)
	defer server.Close()

	base, err := discovery.ParseServerURL(server.URL + "/prefix/")
	if err != nil {
		t.Fatal(err)
	}

	return discovery.Fetch(t.Context(), server.Client(), base) //nolint:wrapcheck // The test checks the error.
}

// assertError checks that err contains want, or that there is none.
func assertError(t *testing.T, err error, want string) {
	t.Helper()

	if want == "" {
		if err != nil {
			t.Fatal(err)
		}

		return
	}

	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("got error %v, want %q", err, want)
	}
}

func TestAuthenticationValidate(t *testing.T) {
	t.Parallel()

	oidc := &discovery.OIDC{Issuer: testIssuer, ClientID: "up", RedirectURL: testRedirect}
	exec := &discovery.Exec{Cmd: "gcloud", Args: []string{"auth", "print-identity-token"}}

	tests := []struct {
		name    string
		auth    discovery.Authentication
		wantErr string
	}{
		{name: "OIDC", auth: discovery.Authentication{Type: discovery.AuthenticationOIDC, OIDC: oidc}},
		{name: "Exec", auth: discovery.Authentication{Type: discovery.AuthenticationExec, Exec: exec}},
		{name: "no type", auth: discovery.Authentication{OIDC: oidc}, wantErr: `unknown authentication type ""`},
		{
			name:    "OIDC without block",
			auth:    discovery.Authentication{Type: discovery.AuthenticationOIDC},
			wantErr: "exactly the block",
		},
		{
			name:    "OIDC with Exec",
			auth:    discovery.Authentication{Type: discovery.AuthenticationOIDC, OIDC: oidc, Exec: exec},
			wantErr: "exactly the block",
		},
		{
			name: "OIDC without client",
			auth: discovery.Authentication{
				Type: discovery.AuthenticationOIDC,
				OIDC: &discovery.OIDC{Issuer: testIssuer},
			},
			wantErr: "oidc.clientID",
		},
		{name: "localhost redirect", auth: oidcWithRedirect("http://localhost:18080/")},
		{name: "IPv6 loopback redirect with any port", auth: oidcWithRedirect("http://[::1]:0/callback")},
		{name: "redirect on all interfaces", auth: oidcWithRedirect("http://0.0.0.0:18080/"), wantErr: wantLoopback},
		{name: "remote redirect", auth: oidcWithRedirect("http://example.com:18080/"), wantErr: wantLoopback},
		{name: "https redirect", auth: oidcWithRedirect("https://127.0.0.1:18080/"), wantErr: wantLoopback},
		{name: "redirect without port", auth: oidcWithRedirect("http://127.0.0.1/"), wantErr: wantLoopback},
		{
			name: "Exec without command",
			auth: discovery.Authentication{
				Type: discovery.AuthenticationExec,
				Exec: &discovery.Exec{Args: []string{"x"}},
			},
			wantErr: "exec.cmd",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			assertError(t, test.auth.Validate(), test.wantErr)
		})
	}
}

// oidcWithRedirect returns an OIDC authentication with the redirect URL.
func oidcWithRedirect(redirect string) discovery.Authentication {
	return discovery.Authentication{
		Type: discovery.AuthenticationOIDC,
		OIDC: &discovery.OIDC{Issuer: testIssuer, ClientID: "up", RedirectURL: redirect},
	}
}
