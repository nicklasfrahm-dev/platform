package cluster

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/clienttest"
	domain "github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

const (
	// otherContext is a context of the kubeconfig that up does not manage.
	otherContext = "admin@other"
	// otherToken is the token of otherContext.
	otherToken = "other-token"
	// testCluster is a cluster with OIDC authentication.
	testCluster = "cph02"
	// testContext is the context of testCluster.
	testContext = "oidc@" + testCluster
)

// staticClusters serves clusters from memory.
type staticClusters []domain.Cluster

func (s staticClusters) List(context.Context) (domain.ClusterList, error) {
	return domain.ClusterList{Items: s}, nil
}

func (s staticClusters) Get(_ context.Context, name string) (domain.Cluster, error) {
	for _, c := range s {
		if c.Metadata.Name == name {
			return c, nil
		}
	}

	return domain.Cluster{}, fmt.Errorf("%w: %s", domain.ErrNotFound, name)
}

// newClusterServer serves the cluster API to the bearer token clienttest.IDToken.
// cph02 and hel01 have OIDC authentication, cph99 does not.
func newClusterServer(t *testing.T) *httptest.Server {
	t.Helper()

	authority := newTestCertificateAuthority(t)
	oidc := &domain.OIDC{IssuerURL: clienttest.IssuerURL, ClientID: "kubernetes"}
	clusters := staticClusters{
		{Metadata: meta.ObjectMeta{Name: testCluster}, Spec: domain.ClusterSpec{
			Endpoint: "https://cph02.example.com:6443", CertificateAuthority: authority, OIDC: oidc,
		}},
		{Metadata: meta.ObjectMeta{Name: "cph99"}, Spec: domain.ClusterSpec{Endpoint: "https://10.0.20.50:6443"}},
		{Metadata: meta.ObjectMeta{Name: "hel01"}, Spec: domain.ClusterSpec{
			Endpoint: "https://hel01.example.com:6443", CertificateAuthority: authority, OIDC: oidc,
		}},
	}

	mux := http.NewServeMux()
	domain.NewRouter(clusters).Register(mux)

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer "+clienttest.IDToken {
			http.Error(writer, "unauthorized", http.StatusUnauthorized)

			return
		}

		mux.ServeHTTP(writer, req)
	}))
	t.Cleanup(server.Close)

	return server
}

// newTestCertificateAuthority returns a PEM-encoded self-signed certificate.
func newTestCertificateAuthority(t *testing.T) string {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{Organization: []string{"kubernetes"}},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}

	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// writeOtherKubeconfig writes a kubeconfig with a context that up does not
// manage, which is the current one.
func writeOtherKubeconfig(t *testing.T, path string) {
	t.Helper()

	config := clientcmdapi.NewConfig()
	config.Clusters["other"] = &clientcmdapi.Cluster{Server: "https://other.example.com:6443"}
	config.AuthInfos[otherContext] = &clientcmdapi.AuthInfo{Token: otherToken}
	config.Contexts[otherContext] = &clientcmdapi.Context{Cluster: "other", AuthInfo: otherContext}
	config.CurrentContext = otherContext

	err := clientcmd.WriteToFile(*config, path)
	if err != nil {
		t.Fatal(err)
	}
}

// clusterKubeconfigCase is a run of `up cluster kubeconfig` against
// newClusterServer.
type clusterKubeconfigCase struct {
	name         string
	cluster      string
	alias        bool
	signedOut    bool
	wantContexts []string
	wantCurrent  string
	wantOut      []string
	wantErr      string
}

func TestClusterKubeconfig(t *testing.T) {
	t.Parallel()

	switched := []string{`Added cluster "cph02" to `, `Switched to context "oidc@cph02".`}

	tests := []clusterKubeconfigCase{
		{
			name:         "cluster",
			cluster:      testCluster,
			wantContexts: []string{otherContext, testContext},
			wantCurrent:  testContext,
			wantOut:      switched,
		},
		{
			name:         "auth alias",
			cluster:      testCluster,
			alias:        true,
			wantContexts: []string{otherContext, testContext},
			wantCurrent:  testContext,
			wantOut:      switched,
		},
		{
			name:         "all",
			cluster:      allClusters,
			wantContexts: []string{otherContext, testContext, "oidc@hel01"},
			wantCurrent:  otherContext,
			wantOut:      []string{`Added cluster "cph02" to `, `Added cluster "hel01" to `},
		},
		{
			name:    "without oidc",
			cluster: "cph99",
			wantErr: `not found on server "prd": cluster has no OIDC authentication: cph99`,
		},
		{name: "unknown", cluster: "unknown", wantErr: "Hint: See the clusters at http://"},
		{name: "signed out", cluster: testCluster, signedOut: true, wantErr: "Run `up login prd` to sign in."},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			test.run(t)
		})
	}
}

func (test clusterKubeconfigCase) run(t *testing.T) {
	t.Helper()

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

	kubeconfig := filepath.Join(t.TempDir(), "config")
	writeOtherKubeconfig(t, kubeconfig)

	command := "kubeconfig"
	if test.alias {
		command = "auth"
	}

	out, err := run(t, "", command, test.cluster, "--config", sess.ConfigPath, "--kubeconfig", kubeconfig)
	clienttest.AssertError(t, err, test.wantErr)
	clienttest.AssertOutput(t, out, test.wantOut)

	if test.wantErr != "" {
		return
	}

	assertContexts(t, kubeconfig, test.wantContexts, test.wantCurrent)
}

// assertContexts checks the contexts of the kubeconfig at path and that its
// credentials are kept.
func assertContexts(t *testing.T, path string, want []string, current string) {
	t.Helper()

	config, err := clientcmd.LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}

	contexts := make([]string, 0, len(config.Contexts))
	for name := range config.Contexts {
		contexts = append(contexts, name)
	}

	slices.Sort(contexts)

	if !slices.Equal(contexts, want) {
		t.Fatalf("got contexts %q, want %q", contexts, want)
	}

	if config.CurrentContext != current {
		t.Fatalf("got current context %q, want %q", config.CurrentContext, current)
	}

	if config.AuthInfos[otherContext].Token != otherToken {
		t.Fatalf("lost the credentials of %s", otherContext)
	}

	for _, name := range want {
		clusterName, isOIDC := strings.CutPrefix(name, "oidc@")
		if isOIDC && config.Clusters[clusterName] == nil {
			t.Fatalf("missing cluster %s", clusterName)
		}
	}
}

// run executes the command with args and stdin and returns its output.
func run(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()

	return clienttest.Run(t, RootCommand(), stdin, args...)
}
