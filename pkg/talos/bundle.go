package talos

import (
	"bytes"
	"encoding/pem"
	"errors"
	"fmt"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"go.yaml.in/yaml/v4"
)

var (
	// ErrInvalidSecretBundle is returned if a secret bundle is incomplete or
	// malformed.
	ErrInvalidSecretBundle = errors.New("invalid secret bundle")
	// ErrSecretBundleMismatch is returned if a secret bundle belongs to
	// another cluster.
	ErrSecretBundleMismatch = errors.New("secret bundle belongs to another cluster")
)

// ValidateSecretBundle checks that data is a complete secret bundle, as
// written by talosctl gen secrets. If certificateAuthority is set, the
// Kubernetes certificate authority of the bundle must be that certificate,
// which the meta.yaml of a cluster publishes, so that the bundle of one
// cluster is not mistaken for the one of another.
func ValidateSecretBundle(data []byte, certificateAuthority string) error {
	var bundle secrets.Bundle

	err := yaml.Unmarshal(data, &bundle)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidSecretBundle, err)
	}

	err = bundle.Validate(config.TalosVersionCurrent)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidSecretBundle, err)
	}

	if certificateAuthority == "" {
		return nil
	}

	if bundle.Certs.K8s == nil || !samePEM(bundle.Certs.K8s.Crt, []byte(certificateAuthority)) {
		return fmt.Errorf("%w: its Kubernetes certificate authority is not the certificateAuthority of %s",
			ErrSecretBundleMismatch, MetaFile)
	}

	return nil
}

// samePEM reports whether a and b contain the same PEM blocks, regardless of
// their formatting.
func samePEM(a, b []byte) bool {
	blockA, _ := pem.Decode(a)
	blockB, _ := pem.Decode(b)

	return blockA != nil && blockB != nil && bytes.Equal(blockA.Bytes, blockB.Bytes)
}
