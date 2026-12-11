package cluster

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"go.yaml.in/yaml/v4"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/clienttest"
	secretdomain "github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
	"github.com/nicklasfrahm-dev/platform/pkg/talos"
	"github.com/nicklasfrahm-dev/platform/pkg/talos/talostest"
)

const (
	// bundleCluster is the cluster of writeClusterHome.
	bundleCluster = "cph99"
	// bundleKey is where the server stores the secret bundle of bundleCluster.
	bundleKey = "/clusters/cph99/TALOS_SECRETS"
	fileFlag  = "--file"
	// alpacaHost and elkHost are the hosts of the first two nodes of
	// bundleCluster.
	alpacaHost = "10.0.0.1"
	elkHost    = "10.0.0.5"
	// dnsPatch is a patch of all nodes of bundleCluster.
	dnsPatch = "machine:\n  network:\n    nameservers:\n      - 9.9.9.9\n"
)

// scopeProvider stores secrets in memory by their folder and key.
type scopeProvider struct {
	mu      sync.Mutex
	secrets map[string]string
}

func newScopeProvider(imported string) *scopeProvider {
	provider := &scopeProvider{secrets: map[string]string{}}
	if imported != "" {
		provider.secrets[bundleKey] = imported
	}

	return provider
}

func (*scopeProvider) Name() string { return "memory" }

func (*scopeProvider) List(context.Context, secretdomain.Scope) ([]secretdomain.Entry, error) {
	return []secretdomain.Entry{}, nil
}

func (*scopeProvider) ListAll(context.Context, string) (map[string][]secretdomain.Entry, error) {
	return map[string][]secretdomain.Entry{}, nil
}

func (p *scopeProvider) Get(_ context.Context, scope secretdomain.Scope, key string) (secretdomain.Entry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	value, ok := p.secrets[scope.Path+"/"+key]
	if !ok {
		return secretdomain.Entry{}, secretdomain.ErrNotFound
	}

	return secretdomain.Entry{Key: key, Value: value}, nil
}

func (p *scopeProvider) Set(
	_ context.Context,
	scope secretdomain.Scope,
	key, value string,
) (secretdomain.Entry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.secrets[scope.Path+"/"+key] = value

	return secretdomain.Entry{Key: key, Version: 1}, nil
}

func (*scopeProvider) Delete(context.Context, secretdomain.Scope, string) (secretdomain.Entry, error) {
	return secretdomain.Entry{}, secretdomain.ErrNotFound
}

func (p *scopeProvider) bundle() string {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.secrets[bundleKey]
}

// noInstances deploys no services.
type noInstances struct{}

func (noInstances) Instances(context.Context, string) (service.InstanceList, error) {
	return service.InstanceList{}, service.ErrNotFound
}

func (noInstances) AllInstances(context.Context) (service.InstanceList, error) {
	return service.InstanceList{}, nil
}

// newBundleSession returns a signed in session of a server that stores the
// secret bundles of clusters in provider, and its output.
func newBundleSession(t *testing.T, provider *scopeProvider) (*session, *bytes.Buffer) {
	t.Helper()

	mux := http.NewServeMux()
	secretdomain.NewRouter(secretdomain.NewService(provider, noInstances{}, slog.New(slog.DiscardHandler))).Register(mux)

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer "+clienttest.IDToken {
			http.Error(writer, "unauthorized", http.StatusUnauthorized)

			return
		}

		mux.ServeHTTP(writer, req)
	}))
	t.Cleanup(server.Close)

	sess, out := clienttest.NewTestSession(t, clienttest.OIDCServer(server.URL, clienttest.IssuerURL))
	creds := client.Credentials{
		Issuer: clienttest.IssuerURL, ClientID: "up", IDToken: clienttest.IDToken, Expiry: time.Now().Add(time.Hour),
	}

	err := creds.Save(client.CredentialsPath(sess.ConfigPath, clienttest.ServerName))
	if err != nil {
		t.Fatal(err)
	}

	return &session{Session: sess}, out
}

// newBundle generates a secret bundle and returns it with its Kubernetes
// certificate authority.
func newBundle(t *testing.T) (string, string) {
	t.Helper()

	bundle, err := secrets.NewBundle(secrets.NewFixedClock(time.Now()), config.TalosVersionCurrent)
	if err != nil {
		t.Fatal(err)
	}

	data, err := yaml.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}

	return string(data), string(bundle.Certs.K8s.Crt)
}

// writeClusterHome writes the directory of the clusters with bundleCluster,
// whose meta.yaml publishes authority unless it is empty, and its secret
// bundle. It returns the directory of the clusters.
func writeClusterHome(t *testing.T, authority, bundle string) string {
	t.Helper()

	home := t.TempDir()
	dir := filepath.Join(home, bundleCluster)

	meta := "name: cph99\nendpoint: https://cph99.example.com:6443\ndomain: example.com\n" +
		"pools:\n  - name: controlplane\n    role: controlplane\n    nodes:\n      - name: alpaca\n        host: 10.0.0.1\n" +
		"  - name: pi5\n    role: worker\n    nodes:\n      - name: elk\n        host: 10.0.0.5\n      - host: 10.0.0.6\n"
	if authority != "" {
		meta += "certificateAuthority: |\n  " + strings.ReplaceAll(strings.TrimSpace(authority), "\n", "\n  ") + "\n"
	}

	files := map[string]string{talos.MetaFile: meta, talos.SecretBundleFile: bundle, "patches/00-dns.yaml": dnsPatch}

	for name, data := range files {
		path := filepath.Join(dir, name)

		err := os.MkdirAll(filepath.Dir(path), 0o750)
		if err == nil {
			err = os.WriteFile(path, []byte(data), 0o600)
		}

		if err != nil {
			t.Fatal(err)
		}
	}

	return home
}

// importCase is a run of `up cluster import` for bundleCluster, whose
// directory contains bundle.
type importCase struct {
	name      string
	authority string
	bundle    string
	imported  string
	args      []string
	wantOut   []string
	wantErr   string
	want      string
}

func TestClusterImport(t *testing.T) {
	t.Parallel()

	bundle, authority := newBundle(t)
	other, _ := newBundle(t)
	otherFile := filepath.Join(t.TempDir(), "other.yaml")

	err := os.WriteFile(otherFile, []byte(other), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	tests := []importCase{
		{
			name:      "new",
			authority: authority,
			wantOut:   []string{`Imported the secret bundle of "cph99". (prd:/clusters/cph99/TALOS_SECRETS, version 1)`},
			want:      bundle,
		},
		{name: "same", imported: bundle, wantOut: []string{"is already imported"}, want: bundle},
		{name: "other", imported: bundle, args: []string{fileFlag, otherFile}, wantErr: "--force", want: bundle},
		{name: "other with force", imported: bundle, args: []string{fileFlag, otherFile, "--force"}, want: other},
		{
			name:      "bundle of another cluster",
			authority: authority,
			args:      []string{fileFlag, otherFile},
			wantErr:   "secret bundle belongs to another cluster",
		},
		{name: "missing file", args: []string{fileFlag, otherFile + ".missing"}, wantErr: "Point --file to the secrets.yaml"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			test.bundle = bundle
			test.run(t)
		})
	}
}

func (test importCase) run(t *testing.T) {
	t.Helper()

	provider := newScopeProvider(test.imported)
	sess, _ := newBundleSession(t, provider)
	home := writeClusterHome(t, test.authority, test.bundle)
	args := append([]string{"import", bundleCluster, "--config", sess.ConfigPath, "--" + clusterHomeFlag, home},
		test.args...)

	out, err := run(t, "", args...)
	clienttest.AssertError(t, err, test.wantErr)
	clienttest.AssertOutput(t, out, test.wantOut)

	if got := provider.bundle(); got != test.want {
		t.Fatalf("got bundle %q, want %q", got, test.want)
	}
}

func TestClusterImportUnknownCluster(t *testing.T) {
	t.Parallel()

	_, err := run(t, "", "import", "unknown", "--"+clusterHomeFlag, t.TempDir())
	clienttest.AssertError(t, err, "Run up in the root of the platform repository")
}

// rolloutCase is a run of `up cluster rollout` for bundleCluster.
type rolloutCase struct {
	name      string
	bundle    string
	authority string
	nodes     *talostest.Nodes
	// patch replaces the patch of all nodes.
	patch       string
	wantOut     []string
	wantErr     string
	wantApplied []string
}

func TestClusterRollout(t *testing.T) {
	t.Parallel()

	bundle, authority := newBundle(t)
	elk := map[string]bool{elkHost: true}

	tests := []rolloutCase{
		{
			name:   "rolled out",
			bundle: bundle,
			wantOut: []string{
				"Generated configs for 3 nodes", "applied, ready", `Rolled out configs to 3 nodes of "cph99".`,
			},
			wantApplied: []string{alpacaHost, elkHost, "10.0.0.6"},
		},
		{
			name:        "config rejected",
			bundle:      bundle,
			nodes:       &talostest.Nodes{Reject: elk},
			wantOut:     []string{"elk", "failed", talostest.ErrRejected.Error()},
			wantErr:     "rollout stopped at elk, 1 of 3 nodes were left alone",
			wantApplied: []string{alpacaHost},
		},
		{
			name:        "not ready",
			bundle:      bundle,
			nodes:       &talostest.Nodes{Unready: elk},
			wantOut:     []string{"elk", "failed", "stage is booting"},
			wantErr:     "rollout stopped at elk",
			wantApplied: []string{alpacaHost, elkHost},
		},
		{
			name:    "generation fails",
			bundle:  bundle,
			patch:   "machine: [\n",
			wantOut: []string{"Generating configs"},
			wantErr: "failed to load patches",
		},
		{name: "not imported", wantErr: "Import it with `up cluster import cph99`."},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			test.authority = authority
			test.run(t)
		})
	}
}

func (test rolloutCase) run(t *testing.T) {
	t.Helper()

	nodes := test.nodes
	if nodes == nil {
		nodes = &talostest.Nodes{}
	}

	sess, out := newBundleSession(t, newScopeProvider(test.bundle))
	sess.dial = nodes.Dialer
	sess.pollInterval = time.Millisecond
	sess.readyTimeout = 50 * time.Millisecond

	// The bundle of the working copy is never used.
	home := writeClusterHome(t, test.authority, "ignored: true\n")

	if test.patch != "" {
		err := os.WriteFile(filepath.Join(home, bundleCluster, "patches", "00-dns.yaml"), []byte(test.patch), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	err := sess.rollout(t.Context(), home, bundleCluster)
	clienttest.AssertError(t, err, test.wantErr)
	clienttest.AssertOutput(t, out.String(), test.wantOut)

	if applied := nodes.AppliedHosts(); !slices.Equal(applied, test.wantApplied) {
		t.Fatalf("got configs applied to %q, want %q", applied, test.wantApplied)
	}
}
