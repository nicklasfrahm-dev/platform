// Package discovery serves the configuration that clients of up pull from
// the server, so that users only have to know the URL of the server.
package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

const (
	// Path is the public, unauthenticated path of the client configuration.
	Path = "/.well-known/up-configuration"
	// Kind is the kind of the client configuration.
	Kind = "ClientConfiguration"
	// Name is the name of the client configuration, of which a server has
	// exactly one.
	Name = "default"
)

const (
	schemeHTTP  = "http"
	schemeHTTPS = "https"
)

// maxDocumentSize limits the size of a client configuration read by a client.
const maxDocumentSize = 1 << 20

// AuthenticationType is how a client authenticates to the server.
type AuthenticationType string

const (
	// AuthenticationOIDC signs in with OpenID Connect and sends the ID token.
	AuthenticationOIDC AuthenticationType = "OIDC"
	// AuthenticationExec runs a command that prints the token to send.
	AuthenticationExec AuthenticationType = "Exec"
)

var (
	errScheme   = errors.New("server URL must use http or https")
	errHost     = errors.New("server URL must have a host")
	errStatus   = errors.New("unexpected status")
	errResource = errors.New("unexpected resource")
	errType     = errors.New("unknown authentication type")
	errMode     = errors.New("authentication must configure exactly the block of its type")
	errOIDC     = errors.New("oidc.issuer, oidc.clientID and oidc.redirectURL are required")
	errRedirect = errors.New("oidc.redirectURL must be an http URL with a port on the loopback interface")
	errExec     = errors.New("exec.cmd is required")
)

// ClientConfiguration is the configuration that the clients of a server pull
// from it. It has the shape of a Kubernetes resource, so that more settings
// can be added to its spec later.
type ClientConfiguration struct {
	// APIVersion is meta.APIVersion.
	APIVersion string `json:"apiVersion"`
	// Kind is Kind.
	Kind string `json:"kind"`
	// Metadata names the configuration.
	Metadata meta.ObjectMeta `json:"metadata"`
	// Spec is the configuration of the clients.
	Spec ClientConfigurationSpec `json:"spec"`
	// Status describes the server.
	Status ClientConfigurationStatus `json:"status"`
}

// ClientConfigurationSpec is the configuration of the clients, which they
// store as pulled from the server.
type ClientConfigurationSpec struct {
	// Authentication is how clients authenticate to the server.
	Authentication Authentication `json:"authentication" yaml:"authentication"`
}

// ClientConfigurationStatus describes the server.
type ClientConfigurationStatus struct {
	// Version is the version of the server.
	Version string `json:"version"`
}

// Authentication configures how a client authenticates. Exactly the block
// that matches Type is set.
type Authentication struct {
	// Type selects the block that configures the authentication.
	Type AuthenticationType `json:"type" yaml:"type"`
	// OIDC is set if Type is AuthenticationOIDC.
	OIDC *OIDC `json:"oidc,omitempty" yaml:"oidc,omitempty"`
	// Exec is set if Type is AuthenticationExec.
	Exec *Exec `json:"exec,omitempty" yaml:"exec,omitempty"`
}

// OIDC signs in with OpenID Connect, using the authorization code flow with
// PKCE as a public client.
type OIDC struct {
	// Issuer is the OpenID Connect issuer.
	Issuer string `json:"issuer" yaml:"issuer"`
	// ClientID is the client registered with the issuer.
	ClientID string `json:"clientID" yaml:"clientID"` //nolint:tagliatelle // Matches the Kubernetes style.
	// Scopes are the scopes to request, which carry the claims the server
	// needs.
	Scopes []string `json:"scopes,omitempty" yaml:"scopes,omitempty"`
	// RedirectURL is the loopback URL that the issuer redirects the client
	// to after signing in (RFC 8252). It must be registered with the issuer.
	RedirectURL string `json:"redirectURL" yaml:"redirectURL"` //nolint:tagliatelle // Matches clientID.
}

// Exec runs a command that prints the bearer token to standard output.
type Exec struct {
	// Cmd is the command to run.
	Cmd string `json:"cmd" yaml:"cmd"`
	// Args are the arguments of the command.
	Args []string `json:"args,omitempty" yaml:"args,omitempty"`
}

// New returns the client configuration of a server with the given version.
func New(serverVersion string, spec ClientConfigurationSpec) ClientConfiguration {
	return ClientConfiguration{
		APIVersion: meta.APIVersion,
		Kind:       Kind,
		Metadata:   meta.ObjectMeta{Name: Name},
		Spec:       spec,
		Status:     ClientConfigurationStatus{Version: serverVersion},
	}
}

// Validate checks that the resource is a client configuration and that its
// spec is valid.
func (c ClientConfiguration) Validate() error {
	if c.APIVersion != meta.APIVersion || c.Kind != Kind {
		return fmt.Errorf("%w %s %s, want %s %s", errResource, c.APIVersion, c.Kind, meta.APIVersion, Kind)
	}

	return c.Spec.Validate()
}

// Validate checks the configuration of the clients.
func (s ClientConfigurationSpec) Validate() error {
	return s.Authentication.Validate()
}

// Validate checks that the block matching the type is set and complete, and
// that no other block is set.
func (a Authentication) Validate() error {
	switch a.Type {
	case AuthenticationOIDC:
		if a.OIDC == nil || a.Exec != nil {
			return fmt.Errorf("%w: %s", errMode, a.Type)
		}

		return a.OIDC.validate()
	case AuthenticationExec:
		if a.Exec == nil || a.OIDC != nil {
			return fmt.Errorf("%w: %s", errMode, a.Type)
		}

		return a.Exec.validate()
	default:
		return fmt.Errorf("%w %q, want %s or %s", errType, a.Type, AuthenticationOIDC, AuthenticationExec)
	}
}

func (o *OIDC) validate() error {
	if o.Issuer == "" || o.ClientID == "" || o.RedirectURL == "" {
		return errOIDC
	}

	_, err := ParseLoopbackURL(o.RedirectURL)

	return err
}

// ParseLoopbackURL parses the redirect URL of a client, which must be an
// http URL with a port on the loopback interface, so that a server cannot
// make its clients listen on other interfaces. Port 0 picks a free port.
func ParseLoopbackURL(raw string) (*url.URL, error) {
	redirect, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid oidc.redirectURL: %w", err)
	}

	if redirect.Scheme != schemeHTTP || redirect.Port() == "" || !isLoopback(redirect.Hostname()) {
		return nil, fmt.Errorf("%w: %s", errRedirect, raw)
	}

	return redirect, nil
}

// isLoopback reports whether host only resolves to the loopback interface.
func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}

	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}

func (e *Exec) validate() error {
	if e.Cmd == "" {
		return errExec
	}

	return nil
}

// Handler serves config as JSON.
func Handler(config ClientConfiguration) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		body, err := json.Marshal(config)
		if err != nil {
			http.Error(writer, "failed to encode client configuration", http.StatusInternalServerError)

			return
		}

		writer.Header().Set("Content-Type", "application/json")
		writer.Header().Set("Cache-Control", "no-store")

		_, _ = writer.Write(body)
	})
}

// Register serves config at Path on mux.
func Register(mux *http.ServeMux, config ClientConfiguration) {
	mux.Handle("GET "+Path, Handler(config))
}

// ParseServerURL parses the base URL of a server. A URL without a scheme
// defaults to https. Default ports, trailing slashes, queries and fragments
// are dropped, so that the host of the URL is the host and port of its
// origin.
func ParseServerURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}

	server, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid server URL: %w", err)
	}

	if server.Scheme != schemeHTTP && server.Scheme != schemeHTTPS {
		return nil, errScheme
	}

	if server.Host == "" {
		return nil, errHost
	}

	port := server.Port()
	if (server.Scheme == schemeHTTP && port == "80") || (server.Scheme == schemeHTTPS && port == "443") {
		server.Host = strings.TrimSuffix(server.Host, ":"+port)
	}

	server.Path = strings.TrimRight(server.Path, "/")
	server.RawPath = ""
	server.RawQuery = ""
	server.Fragment = ""

	return server, nil
}

// Fetch pulls the client configuration of the server at the base URL server
// and validates it. It is not trusted: clients must let users review it, as
// an Exec block runs a command chosen by the server.
func Fetch(ctx context.Context, client *http.Client, server *url.URL) (ClientConfiguration, error) {
	target := server.JoinPath(Path).String()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return ClientConfiguration{}, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return ClientConfiguration{}, fmt.Errorf("failed to fetch %s: %w", target, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return ClientConfiguration{}, fmt.Errorf("failed to fetch %s: %w: %s", target, errStatus, resp.Status)
	}

	var config ClientConfiguration

	err = json.NewDecoder(io.LimitReader(resp.Body, maxDocumentSize)).Decode(&config)
	if err != nil {
		return ClientConfiguration{}, fmt.Errorf("failed to decode %s: %w", target, err)
	}

	err = config.Validate()
	if err != nil {
		return ClientConfiguration{}, fmt.Errorf("invalid client configuration %s: %w", target, err)
	}

	return config, nil
}
