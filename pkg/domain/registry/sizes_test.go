package registry_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
)

// manifests are the manifests of the public repository nicklasfrahm-dev/images/up:
// a multi-platform image with an attestation and a single image.
//
//nolint:gochecknoglobals // Fixed test data.
var manifests = map[string]string{
	index: `{"manifests": [
	  {"digest": "sha256:amd64", "size": 1, "platform": {"os": "linux", "architecture": "amd64"}},
	  {"digest": "sha256:arm64", "size": 1, "platform": {"os": "linux", "architecture": "arm64", "variant": "v8"}},
	  {"digest": "sha256:attestation", "size": 1, "platform": {"os": "unknown", "architecture": "unknown"}}
	]}`,
	// The platforms share a layer.
	"sha256:amd64": `{"config": {"digest": "sha256:c1", "size": 100},
	  "layers": [{"digest": "sha256:shared", "size": 1000}, {"digest": "sha256:l1", "size": 2000}]}`,
	"sha256:arm64": `{"config": {"digest": "sha256:c2", "size": 100},
	  "layers": [{"digest": "sha256:shared", "size": 1000}, {"digest": "sha256:l2", "size": 900}]}`,
	chartDigest: `{"config": {"digest": "sha256:c3", "size": 10}, "layers": [{"digest": "sha256:l3", "size": 500}]}`,
}

// configs are the configs of the images, which hold their platform.
//
//nolint:gochecknoglobals // Fixed test data.
var configs = map[string]string{
	"sha256:c3": `{"os": "linux", "architecture": "riscv64"}`,
}

const (
	// index is a multi-platform image with an attestation.
	index = "sha256:index"
	// chartDigest is an artifact with a single image.
	chartDigest = "sha256:chart"
)

// registryCounts counts the requests to a fake registry.
type registryCounts struct {
	tokens    atomic.Int32
	manifests atomic.Int32
}

// newRegistry fakes an OCI registry. Its first token is already expired.
func newRegistry(t *testing.T, counts *registryCounts) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/token" {
			if req.URL.Query().Get("scope") != "repository:nicklasfrahm-dev/images/up:pull" {
				writer.WriteHeader(http.StatusUnauthorized)

				return
			}

			if counts.tokens.Add(1) == 1 {
				_, _ = writer.Write([]byte(`{"token": "expired"}`))

				return
			}

			_, _ = writer.Write([]byte(`{"token": "valid"}`))

			return
		}

		if req.Header.Get("Authorization") != "Bearer valid" {
			writer.WriteHeader(http.StatusUnauthorized)

			return
		}

		config, isBlob := strings.CutPrefix(req.URL.Path, "/v2/nicklasfrahm-dev/images/up/blobs/")
		if isBlob && configs[config] != "" {
			_, _ = writer.Write([]byte(configs[config]))

			return
		}

		digest, ok := strings.CutPrefix(req.URL.Path, "/v2/nicklasfrahm-dev/images/up/manifests/")
		if !ok || manifests[digest] == "" {
			writer.WriteHeader(http.StatusNotFound)

			return
		}

		counts.manifests.Add(1)
		_, _ = writer.Write([]byte(manifests[digest]))
	}))
	t.Cleanup(server.Close)

	return server
}

// total returns the size of blobs.
func total(blobs []registry.Blob) int64 {
	var size int64
	for _, blob := range blobs {
		size += blob.Size
	}

	return size
}

func TestSizes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		digest string
		want   int64
	}{
		// Both platforms count with the layer they share once, the
		// attestation does not.
		{digest: index, want: 100 + 1000 + 2000 + 100 + 900},
		{digest: "sha256:chart", want: 10 + 500},
	}

	for _, test := range tests {
		t.Run(test.digest, func(t *testing.T) {
			t.Parallel()

			var counts registryCounts

			sizes := registry.NewSizes(newRegistry(t, &counts).URL + "/")

			blobs, err := sizes.Blobs(t.Context(), "nicklasfrahm-dev/images/up", test.digest)
			if size := total(blobs); err != nil || size != test.want {
				t.Fatalf("got size %d and error %v, want %d", size, err, test.want)
			}

			// The expired token was replaced.
			if got := counts.tokens.Load(); got != 2 {
				t.Fatalf("got %d token requests, want 2", got)
			}

			// Sizes of digests are cached.
			requests := counts.manifests.Load()

			_, _ = sizes.Blobs(t.Context(), "nicklasfrahm-dev/images/up", test.digest)

			if got := counts.manifests.Load(); got != requests {
				t.Fatalf("got %d manifest requests, want %d because sizes are cached", got, requests)
			}
		})
	}
}

func TestSizesErrors(t *testing.T) {
	t.Parallel()

	var counts registryCounts

	sizes := registry.NewSizes(newRegistry(t, &counts).URL)

	tests := []struct {
		name       string
		repository string
		digest     string
	}{
		{name: "private repository", repository: "nicklasfrahm-dev/private", digest: index},
		{name: "missing digest", repository: "nicklasfrahm-dev/images/up", digest: "sha256:nope"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := sizes.Blobs(t.Context(), test.repository, test.digest)
			if err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestPlatforms(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		digest string
		want   []string
	}{
		{
			// Attestations are left out and variants are kept.
			name:   "multi-platform image",
			digest: index,
			want:   []string{"sha256:amd64 linux/amd64", "sha256:arm64 linux/arm64/v8"},
		},
		{
			// The platform of a single image is read from its config.
			name:   "single image",
			digest: chartDigest,
			want:   []string{chartDigest + " linux/riscv64"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			sizes := registry.NewSizes(newRegistry(t, &registryCounts{}).URL)

			platforms, err := sizes.Platforms(t.Context(), "nicklasfrahm-dev/images/up", test.digest)
			if err != nil {
				t.Fatal(err)
			}

			got := make([]string, 0, len(platforms))
			for _, platform := range platforms {
				got = append(got, platform.Digest+" "+platform.String())
			}

			if strings.Join(got, ",") != strings.Join(test.want, ",") {
				t.Errorf("Platforms() = %v, want %v", got, test.want)
			}
		})
	}
}
