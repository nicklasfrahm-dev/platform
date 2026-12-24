package ui_test

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/pubsub"
	"github.com/nicklasfrahm-dev/platform/pkg/ui"
)

const (
	dexSecretKey   = "CLIENT_SECRET"
	dexSecretValue = "s3cr3t-value"
	revealPath     = "/app/services/dex/secrets/" + dexEnvironment + "/" + dexSecretKey + "/reveal"
	maskPath       = "/app/services/dex/secrets/" + dexEnvironment + "/" + dexSecretKey + "/mask"
	valuePath      = "/app/services/dex/secrets/" + dexEnvironment + "/" + dexSecretKey + "/value"
	dexEnvironment = "prd"
	dexTenant      = "platform"

	clusterBundleID    = "s3cr3t-bundle"
	clusterBundleValue = "cluster:\n  id: " + clusterBundleID + "\n"
	clusterStream      = "/app/events/clusters/" + location
	bundleRevealPath   = "/app/clusters/" + location + "/secret-bundle/reveal"
	bundleMaskPath     = "/app/clusters/" + location + "/secret-bundle/mask"
	bundleValuePath    = "/app/clusters/" + location + "/secret-bundle/value"
)

// crossSite are the headers of a request from another site.
func crossSite() http.Header {
	return http.Header{"Sec-Fetch-Site": {"cross-site"}}
}

// fakeSecrets serves one secret of dex in prd.
type fakeSecrets struct {
	disabled bool
}

func (f fakeSecrets) Enabled() bool { return !f.disabled }

func (fakeSecrets) List(_ context.Context, name, environment string) (secret.SecretList, error) {
	if name != dex || environment != dexEnvironment {
		return secret.SecretList{}, secret.ErrNotDeployed
	}

	return secret.SecretList{Items: []secret.Secret{{
		Metadata: meta.Object(dexSecretKey, ""),
		Spec:     secret.SecretSpec{Service: dex, Environment: environment},
		Status:   secret.SecretStatus{Tenant: dexTenant, Path: "/" + dexTenant + "/" + dex, Version: 3},
	}}}, nil
}

func (fakeSecrets) Get(_ context.Context, name, environment, key string) (secret.Secret, error) {
	if name != dex || environment != dexEnvironment || key != dexSecretKey {
		return secret.Secret{}, secret.ErrNotFound
	}

	return secret.Secret{
		Metadata: meta.Object(key, ""),
		Spec:     secret.SecretSpec{Service: dex, Environment: environment, Value: dexSecretValue},
	}, nil
}

func (fakeSecrets) GetClusterSecretBundle(_ context.Context, name string) (secret.ClusterSecretBundle, error) {
	if name != location {
		return secret.ClusterSecretBundle{}, secret.ErrNotFound
	}

	return secret.ClusterSecretBundle{
		Metadata: meta.Object(name, ""),
		Spec:     secret.ClusterSecretBundleSpec{Value: clusterBundleValue},
	}, nil
}

func (fakeSecrets) Subscribe() (<-chan struct{}, func()) {
	return nil, func() {}
}

func newSecretsServer(t *testing.T, secrets ui.SecretService) *httptest.Server {
	t.Helper()

	router := ui.NewRouter(ui.Services{
		Configuration: fakeConfiguration{events: pubsub.NewBroker[configuration.Revision]()},
		Services:      fakeServices{},
		Clusters:      fakeClusters{},
		Machines:      fakeMachines{},
		Tasks:         &fakeTasks{},
		Secrets:       secrets,
	}, slog.New(slog.DiscardHandler), time.Hour)

	mux := http.NewServeMux()
	router.Register(mux)

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return server
}

func TestSecretsTab(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		secrets fakeSecrets
		path    string
		want    []string
	}{
		{
			name:    "masked secrets",
			secrets: fakeSecrets{},
			path:    dexStream + "?tab=secrets",
			want:    []string{dexSecretKey, revealPath, `data-tab-panel="instances" hidden`},
		},
		{
			name:    "instances by default",
			secrets: fakeSecrets{},
			path:    dexStream,
			want:    []string{dexSecretKey, `data-tab-panel="secrets" hidden`},
		},
		{
			name:    "not configured",
			secrets: fakeSecrets{disabled: true},
			path:    dexStream + "?tab=secrets",
			want:    []string{"Secret management is not configured"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			server := newSecretsServer(t, test.secrets)

			names, data := openStream(t, server, test.path).next(t, 2)
			if names[1] != evServiceDetail {
				t.Fatalf("got events %v, want %s", names, evServiceDetail)
			}

			for _, want := range test.want {
				if !strings.Contains(data, want) {
					t.Errorf("stream does not contain %q:\n%s", want, data)
				}
			}

			if strings.Contains(data, dexSecretValue) {
				t.Fatal("stream reveals the value of a secret")
			}
		})
	}
}

func TestRevealSecret(t *testing.T) {
	t.Parallel()

	server := newSecretsServer(t, fakeSecrets{})

	tests := []struct {
		name   string
		path   string
		header http.Header
		status int
		want   string
	}{
		{name: "reveals", path: revealPath, status: http.StatusOK, want: dexSecretValue},
		{name: "copies", path: revealPath, status: http.StatusOK, want: `data-copy="` + dexSecretValue + `"`},
		{name: "hides", path: revealPath, status: http.StatusOK, want: `hx-get="` + maskPath + `"`},
		{name: "keeps the toggle in place", path: revealPath, status: http.StatusOK, want: `hx-swap="outerHTML"`},
		{name: "missing secret", path: strings.Replace(revealPath, dexSecretKey, "MISSING", 1),
			status: http.StatusOK, want: secret.ErrNotFound.Error()},
		{name: "cross-site request", path: revealPath,
			header: crossSite(), status: http.StatusForbidden},
		{name: "reveals bundle", path: bundleRevealPath, status: http.StatusOK, want: clusterBundleID},
		{name: "hides bundle", path: bundleRevealPath, status: http.StatusOK, want: `hx-get="` + bundleMaskPath + `"`},
		{name: "missing bundle", path: strings.Replace(bundleRevealPath, location, "nope", 1),
			status: http.StatusOK, want: "up cluster import nope"},
		{name: "cross-site bundle request", path: bundleRevealPath,
			header: crossSite(), status: http.StatusForbidden},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+test.path, nil)
			if err != nil {
				t.Fatal(err)
			}

			maps.Copy(req.Header, test.header)

			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}

			defer func() { _ = resp.Body.Close() }()

			body, _ := io.ReadAll(resp.Body)

			if resp.StatusCode != test.status {
				t.Fatalf("got %d, want %d: %s", resp.StatusCode, test.status, body)
			}

			if !strings.Contains(string(body), test.want) {
				t.Fatalf("response does not contain %q:\n%s", test.want, body)
			}

			if test.status == http.StatusOK && resp.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("got Cache-Control %q, want no-store", resp.Header.Get("Cache-Control"))
			}
		})
	}
}

func TestMaskSecret(t *testing.T) {
	t.Parallel()

	server := newSecretsServer(t, fakeSecrets{})

	tests := []struct {
		name   string
		path   string
		want   []string
		hidden string
	}{
		{name: "secret", path: maskPath, want: []string{revealPath, `data-copy-url="` + valuePath + `"`},
			hidden: dexSecretValue},
		{name: "bundle", path: bundleMaskPath, want: []string{bundleRevealPath, `data-copy-url="` + bundleValuePath + `"`},
			hidden: clusterBundleID},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+test.path, nil)
			if err != nil {
				t.Fatal(err)
			}

			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}

			defer func() { _ = resp.Body.Close() }()

			body, _ := io.ReadAll(resp.Body)

			if resp.StatusCode != http.StatusOK {
				t.Fatalf("got %d, want %d: %s", resp.StatusCode, http.StatusOK, body)
			}

			// The placeholder is the same as before the value was revealed.
			for _, want := range append(test.want, ">••••••••<") {
				if !strings.Contains(string(body), want) {
					t.Errorf("response does not contain %q:\n%s", want, body)
				}
			}

			if strings.Contains(string(body), test.hidden) {
				t.Fatalf("mask reveals the value of the secret:\n%s", body)
			}
		})
	}
}

func TestSecretValue(t *testing.T) {
	t.Parallel()

	server := newSecretsServer(t, fakeSecrets{})

	tests := []struct {
		name   string
		path   string
		header http.Header
		status int
		want   string
	}{
		{name: "copies", path: valuePath, status: http.StatusOK, want: dexSecretValue},
		{name: "missing secret", path: strings.Replace(valuePath, dexSecretKey, "MISSING", 1),
			status: http.StatusNotFound, want: secret.ErrNotFound.Error()},
		{name: "cross-site request", path: valuePath,
			header: crossSite(), status: http.StatusForbidden},
		{name: "copies bundle", path: bundleValuePath, status: http.StatusOK, want: clusterBundleValue},
		{name: "missing bundle", path: strings.Replace(bundleValuePath, location, "nope", 1),
			status: http.StatusNotFound, want: secret.ErrNotFound.Error()},
		{name: "cross-site bundle request", path: bundleValuePath,
			header: crossSite(), status: http.StatusForbidden},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+test.path, nil)
			if err != nil {
				t.Fatal(err)
			}

			maps.Copy(req.Header, test.header)

			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}

			defer func() { _ = resp.Body.Close() }()

			body, _ := io.ReadAll(resp.Body)

			if resp.StatusCode != test.status {
				t.Fatalf("got %d, want %d: %s", resp.StatusCode, test.status, body)
			}

			if test.status == http.StatusOK && string(body) != test.want {
				t.Fatalf("got %q, want %q", body, test.want)
			}

			if !strings.Contains(string(body), test.want) {
				t.Fatalf("response does not contain %q:\n%s", test.want, body)
			}

			if test.status != http.StatusForbidden && resp.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("got Cache-Control %q, want no-store", resp.Header.Get("Cache-Control"))
			}
		})
	}
}

func TestClusterSecretsTab(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		secrets fakeSecrets
		path    string
		want    []string
	}{
		{
			name:    "masked bundle",
			secrets: fakeSecrets{},
			path:    clusterStream + "?tab=secrets",
			want: []string{
				secret.ClusterSecretBundleKey, bundleRevealPath, `data-copy-url="` + bundleValuePath + `"`,
				"up cluster import " + location, `data-tab-panel="nodes" hidden`,
			},
		},
		{
			name:    "nodes by default",
			secrets: fakeSecrets{},
			path:    clusterStream,
			want:    []string{bundleRevealPath, `data-tab-panel="secrets" hidden`},
		},
		{
			name:    "not configured",
			secrets: fakeSecrets{disabled: true},
			path:    clusterStream + "?tab=secrets",
			want:    []string{"Secret management is not configured"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			server := newSecretsServer(t, test.secrets)

			names, data := openStream(t, server, test.path).next(t, 1)
			if names[0] != evCluster {
				t.Fatalf("got events %v, want %s", names, evCluster)
			}

			for _, want := range test.want {
				if !strings.Contains(data, want) {
					t.Errorf("stream does not contain %q:\n%s", want, data)
				}
			}

			if strings.Contains(data, clusterBundleID) {
				t.Fatal("stream reveals the secret bundle")
			}
		})
	}
}
