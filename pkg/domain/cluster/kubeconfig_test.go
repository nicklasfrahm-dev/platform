package cluster_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

const (
	testIssuer   = "https://auth.example.com"
	testEndpoint = "https://cph02.example.com:6443"
	// testCluster has OIDC authentication.
	testCluster = "cph02"
	// testContext is the context and the user of testCluster.
	testContext = "oidc@" + testCluster
)

// newCertificateAuthority returns a PEM-encoded self-signed certificate.
func newCertificateAuthority(t *testing.T) string {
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

func TestKubeconfig(t *testing.T) {
	t.Parallel()

	authority := newCertificateAuthority(t)
	oidc := &cluster.OIDC{IssuerURL: testIssuer, ClientID: "kubernetes", ExtraScopes: []string{"email", "groups"}}
	invalid := cluster.ErrInvalidCertificateAuthority

	tests := []struct {
		name      string
		authority string
		oidc      *cluster.OIDC
		wantErr   error
		wantArgs  []string
	}{
		{
			name:      "oidc",
			authority: authority,
			oidc:      oidc,
			wantArgs: []string{
				"oidc-login", "get-token", "--oidc-issuer-url=" + testIssuer, "--oidc-client-id=kubernetes",
				"--oidc-extra-scope=email", "--oidc-extra-scope=groups",
			},
		},
		{name: "without oidc", authority: authority, wantErr: cluster.ErrNoKubeconfig},
		{name: "without certificate authority", oidc: oidc, wantErr: invalid},
		{name: "invalid certificate authority", authority: "not a certificate", oidc: oidc, wantErr: invalid},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			resource := cluster.Cluster{
				Metadata: meta.ObjectMeta{Name: testCluster},
				Spec: cluster.ClusterSpec{
					Endpoint: testEndpoint, CertificateAuthority: test.authority, OIDC: test.oidc,
				},
			}

			data, err := cluster.KubeconfigYAML(resource)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("got error %v, want %v", err, test.wantErr)
			}

			if test.wantErr != nil {
				return
			}

			assertKubeconfig(t, data, authority, test.wantArgs)
		})
	}
}

// assertKubeconfig checks that data is a kubeconfig of testCluster that signs
// in with kubelogin using args.
func assertKubeconfig(t *testing.T, data []byte, authority string, args []string) {
	t.Helper()

	config, err := clientcmd.Load(data)
	if err != nil {
		t.Fatalf("failed to load kubeconfig: %v\n%s", err, data)
	}

	current := config.Contexts[config.CurrentContext]
	if config.CurrentContext != testContext || current == nil ||
		current.Cluster != testCluster || current.AuthInfo != testContext {
		t.Fatalf("got context %q: %+v, want %s of cluster %s", config.CurrentContext, current, testContext, testCluster)
	}

	server := config.Clusters[testCluster]
	if server == nil || server.Server != testEndpoint || string(server.CertificateAuthorityData) != authority {
		t.Fatalf("got cluster %+v, want server %s with the certificate authority", server, testEndpoint)
	}

	assertExec(t, config.AuthInfos[testContext], args)
}

// assertExec checks that user signs in with kubelogin using args.
func assertExec(t *testing.T, user *clientcmdapi.AuthInfo, args []string) {
	t.Helper()

	if user == nil || user.Exec == nil {
		t.Fatalf("got user %+v, want an exec plugin", user)
	}

	if user.Exec.Command != "kubectl" || !slices.Equal(user.Exec.Args, args) {
		t.Fatalf("got exec %q %q, want kubectl %q", user.Exec.Command, user.Exec.Args, args)
	}

	if user.Exec.InteractiveMode != clientcmdapi.IfAvailableExecInteractiveMode {
		t.Fatalf("got interactive mode %q, want %q", user.Exec.InteractiveMode, clientcmdapi.IfAvailableExecInteractiveMode)
	}
}

// newKubeconfigMux serves the cluster API for testCluster, which has OIDC
// authentication and authority, and cph99, which has none.
func newKubeconfigMux(authority string) *http.ServeMux {
	indented := "    " + strings.ReplaceAll(strings.TrimSpace(authority), "\n", "\n    ")

	files := fstest.MapFS{
		"clusters/" + testCluster + "/meta.yaml": {Data: []byte(`name: ` + testCluster + `
endpoint: ` + testEndpoint + `
certificateAuthority: |
` + indented + `
oidc:
  issuerURL: ` + testIssuer + `
  clientID: kubernetes
  extraScopes: [email]
pools: []
`)},
		"clusters/cph99/meta.yaml": {Data: []byte("name: cph99\nendpoint: https://10.0.20.50:6443\npools: []\n")},
	}

	service := cluster.NewService(cluster.NewRepository(staticSource{files: files}),
		staticLifecycles{err: errUnavailable}, staticReleases{err: errUnavailable})

	mux := http.NewServeMux()
	cluster.NewRouter(service).Register(mux)

	return mux
}

func TestRouterGetClusterKubeconfig(t *testing.T) {
	t.Parallel()

	authority := newCertificateAuthority(t)
	mux := newKubeconfigMux(authority)

	tests := []struct {
		name       string
		cluster    string
		wantStatus int
	}{
		{name: "oidc", cluster: testCluster, wantStatus: http.StatusOK},
		{name: "without oidc", cluster: "cph99", wantStatus: http.StatusNotFound},
		{name: "unknown", cluster: "unknown", wantStatus: http.StatusNotFound},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet,
				"/api/v1/clusters/"+test.cluster+"/kubeconfig", nil))

			if recorder.Code != test.wantStatus {
				t.Fatalf("got status %d, want %d: %s", recorder.Code, test.wantStatus, recorder.Body)
			}

			if test.wantStatus == http.StatusOK {
				assertDownload(t, recorder, authority)

				return
			}

			var problem cluster.Problem

			err := json.NewDecoder(recorder.Body).Decode(&problem)
			if err != nil || problem.Status != test.wantStatus {
				t.Fatalf("got problem %+v (%v), want status %d", problem, err, test.wantStatus)
			}
		})
	}
}

// assertDownload checks that recorder holds the kubeconfig of testCluster as
// an attachment named after it.
func assertDownload(t *testing.T, recorder *httptest.ResponseRecorder, authority string) {
	t.Helper()

	if got := recorder.Header().Get("Content-Disposition"); got != "attachment; filename="+testCluster+".yaml" {
		t.Fatalf("got Content-Disposition %q, want an attachment named %s.yaml", got, testCluster)
	}

	if got := recorder.Header().Get("Content-Type"); got != "application/yaml" {
		t.Fatalf("got Content-Type %q, want application/yaml", got)
	}

	assertKubeconfig(t, recorder.Body.Bytes(), authority, []string{
		"oidc-login", "get-token", "--oidc-issuer-url=" + testIssuer, "--oidc-client-id=kubernetes",
		"--oidc-extra-scope=email",
	})
}
