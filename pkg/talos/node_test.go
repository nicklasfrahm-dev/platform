package talos_test

import (
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/talos"
)

func TestImageTag(t *testing.T) {
	t.Parallel()

	const version = "v1.34.2"

	tests := []struct {
		image   string
		want    string
		wantErr bool
	}{
		{image: "ghcr.io/siderolabs/kubelet:" + version, want: version},
		{image: "registry.example.com:5000/kubelet:" + version, want: version},
		{image: "ghcr.io/siderolabs/kubelet:" + version + "@sha256:0123abcd", want: version},
		{image: "registry.example.com:5000/kubelet", wantErr: true},
		{image: "", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.image, func(t *testing.T) {
			t.Parallel()

			got, err := talos.ImageTag(test.image)
			if (err != nil) != test.wantErr || got != test.want {
				t.Fatalf("ImageTag() = %q, %v, want %q, error %v", got, err, test.want, test.wantErr)
			}
		})
	}
}
