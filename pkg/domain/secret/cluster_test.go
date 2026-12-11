package secret_test

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"go.yaml.in/yaml/v4"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
)

// newSecretBundle generates a secret bundle as talosctl gen secrets does.
func newSecretBundle(t *testing.T) string {
	t.Helper()

	bundle, err := secrets.NewBundle(secrets.NewFixedClock(time.Now()), config.TalosVersionCurrent)
	if err != nil {
		t.Fatal(err)
	}

	data, err := yaml.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func TestClusterSecretBundle(t *testing.T) {
	t.Parallel()

	provider := newMemoryProvider()
	bundles := newTestService(provider, &recordingPublisher{})
	bundle := newSecretBundle(t)

	stored, err := bundles.SetClusterSecretBundle(t.Context(), "cph02", bundle)
	if err != nil {
		t.Fatal(err)
	}

	if stored.Spec.Value != "" || stored.Metadata.Name != "cph02" || stored.Status.Path != "/clusters/cph02" ||
		stored.Status.Environment != secret.ClusterEnvironment || stored.Status.Key != secret.ClusterSecretBundleKey {
		t.Fatalf("got %+v, want the bundle of cph02 in /clusters/cph02 without its value", stored)
	}

	entry := provider.secrets[secret.ClusterScope("cph02")][secret.ClusterSecretBundleKey]
	if entry.Value != bundle {
		t.Fatal("got no bundle in the folder of the cluster, want it stored as TALOS_SECRETS")
	}

	got, err := bundles.GetClusterSecretBundle(t.Context(), "cph02")
	if err != nil || got.Spec.Value != bundle {
		t.Fatalf("GetClusterSecretBundle() error = %v, want the stored bundle", err)
	}
}

func TestClusterSecretBundleErrors(t *testing.T) {
	t.Parallel()

	bundles := newTestService(newMemoryProvider(), &recordingPublisher{})
	unconfigured := secret.NewService(secret.Unconfigured{}, staticInstances{}, slog.New(slog.DiscardHandler))
	bundle := newSecretBundle(t)

	tests := []struct {
		name    string
		err     error
		wantErr error
	}{
		{
			name:    "path as name",
			err:     errOf(bundles.SetClusterSecretBundle(t.Context(), "../platform", bundle)),
			wantErr: secret.ErrInvalid,
		},
		{
			name:    "upper case name",
			err:     errOf(bundles.GetClusterSecretBundle(t.Context(), "CPH02")),
			wantErr: secret.ErrInvalid,
		},
		{
			name:    "incomplete bundle",
			err:     errOf(bundles.SetClusterSecretBundle(t.Context(), "cph02", "cluster:\n  id: x\n")),
			wantErr: secret.ErrInvalid,
		},
		{
			name:    "too large",
			err:     errOf(bundles.SetClusterSecretBundle(t.Context(), "cph02", strings.Repeat("x", secret.MaxValueSize+1))),
			wantErr: secret.ErrInvalid,
		},
		{
			name:    "missing",
			err:     errOf(bundles.GetClusterSecretBundle(t.Context(), "hel01")),
			wantErr: secret.ErrNotFound,
		},
		{
			name:    "unconfigured",
			err:     errOf(unconfigured.SetClusterSecretBundle(t.Context(), "cph02", bundle)),
			wantErr: secret.ErrNotConfigured,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if !errors.Is(test.err, test.wantErr) {
				t.Fatalf("got %v, want %v", test.err, test.wantErr)
			}
		})
	}
}

func TestClusterSecretBundleRouter(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	secret.NewRouter(newTestService(newMemoryProvider(), &recordingPublisher{})).Register(mux)

	path := "/api/v1/clusters/cph02/secret-bundle"

	body, err := json.Marshal(secret.SecretValue{Value: newSecretBundle(t)})
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		method, path, body string
		want               int
	}{
		{http.MethodGet, path, "", http.StatusNotFound},
		{http.MethodPut, path, `{"value":"cluster: {}"}`, http.StatusBadRequest},
		{http.MethodPut, path, `not json`, http.StatusBadRequest},
		{http.MethodPut, path, string(body), http.StatusOK},
		{http.MethodGet, path, "", http.StatusOK},
		{http.MethodGet, "/api/v1/clusters/CPH02/secret-bundle", "", http.StatusBadRequest},
	}

	// The cases change the same bundle, so they run in order.
	for _, test := range tests {
		req := httptest.NewRequestWithContext(t.Context(), test.method, test.path, strings.NewReader(test.body))
		req.Header.Set("Content-Type", "application/json")

		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, req)

		if recorder.Code != test.want {
			got, _ := io.ReadAll(recorder.Body)
			t.Fatalf("%s %s: got %d (%s), want %d", test.method, test.path, recorder.Code, got, test.want)
		}
	}
}
