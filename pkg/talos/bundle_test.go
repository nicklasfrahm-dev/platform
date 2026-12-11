package talos_test

import (
	"errors"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"go.yaml.in/yaml/v4"

	"github.com/nicklasfrahm-dev/platform/pkg/talos"
)

// newSecretBundle generates a secret bundle as talosctl gen secrets does and
// returns it with its Kubernetes certificate authority.
func newSecretBundle(t *testing.T) ([]byte, string) {
	t.Helper()

	bundle, err := secrets.NewBundle(secrets.NewFixedClock(time.Now()), config.TalosVersionCurrent)
	if err != nil {
		t.Fatal(err)
	}

	data, err := yaml.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}

	return data, string(bundle.Certs.K8s.Crt)
}

func TestValidateSecretBundle(t *testing.T) {
	t.Parallel()

	bundle, authority := newSecretBundle(t)
	_, otherAuthority := newSecretBundle(t)

	tests := []struct {
		name      string
		bundle    []byte
		authority string
		wantErr   error
	}{
		{name: "valid", bundle: bundle},
		{name: "matching certificate authority", bundle: bundle, authority: authority},
		{name: "other cluster", bundle: bundle, authority: otherAuthority, wantErr: talos.ErrSecretBundleMismatch},
		{name: "malformed certificate authority", bundle: bundle, authority: "x", wantErr: talos.ErrSecretBundleMismatch},
		{name: "incomplete", bundle: []byte("cluster:\n  id: x\n"), wantErr: talos.ErrInvalidSecretBundle},
		{name: "malformed", bundle: []byte("cluster: ["), wantErr: talos.ErrInvalidSecretBundle},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			err := talos.ValidateSecretBundle(test.bundle, test.authority)
			if !errors.Is(err, test.wantErr) || (test.wantErr == nil) != (err == nil) {
				t.Fatalf("ValidateSecretBundle() error = %v, want %v", err, test.wantErr)
			}
		})
	}
}
