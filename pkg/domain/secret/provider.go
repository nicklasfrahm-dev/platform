package secret

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

var (
	// ErrNotFound is returned if a secret does not exist.
	ErrNotFound = errors.New("secret not found")
	// ErrNotConfigured is returned if no secret provider is configured.
	ErrNotConfigured = errors.New("secret management is not configured")
	// ErrUnknownProvider is returned if no driver is registered for a provider.
	ErrUnknownProvider = errors.New("unknown secret provider")
	// ErrProvider wraps failures of the secret provider, such as an
	// unreachable API or rejected credentials.
	ErrProvider = errors.New("secret provider failed")
)

// Scope selects the secrets of a service in an environment: the folder Path
// of the environment Environment of the secret provider.
type Scope struct {
	// Environment is the environment of the secret provider, such as prd.
	Environment string
	// Path is the folder of the secrets, such as /platform/up.
	Path string
}

// Entry is a secret as stored by a secret provider.
type Entry struct {
	// ID identifies the secret in the provider, which assigns a new one
	// when the secret is deleted and created again, or is empty if the
	// provider does not assign IDs.
	ID string
	// Key is the name of the secret, such as DATABASE_URL.
	Key string
	// Value is the value of the secret. Lists may leave it empty.
	Value string
	// Version is the version of the secret, or 0 if the provider does not
	// track versions.
	Version int
	// UpdatedAt is when the secret was last changed, or the zero time if the
	// provider does not report it.
	UpdatedAt time.Time
}

// Provider stores secrets. Implementations are drivers registered in a
// Registry, such as Infisical. Missing secrets are reported with errors
// wrapping ErrNotFound and failures of the provider with errors wrapping
// ErrProvider.
type Provider interface {
	// Name identifies the provider, such as infisical.
	Name() string
	// List returns the secrets of the scope. A scope without secrets, also
	// one whose folder does not exist, has none.
	List(ctx context.Context, scope Scope) ([]Entry, error)
	// ListAll returns the secrets of all folders of an environment by their
	// folder, such as /platform/up, without their values.
	ListAll(ctx context.Context, environment string) (map[string][]Entry, error)
	// Get returns a secret with its value.
	Get(ctx context.Context, scope Scope, key string) (Entry, error)
	// Set creates or updates a secret, creating the folder of the scope if
	// needed.
	Set(ctx context.Context, scope Scope, key, value string) (Entry, error)
	// Delete deletes a secret and returns it as it was, without its value.
	Delete(ctx context.Context, scope Scope, key string) (Entry, error)
}

// Factory creates a provider from the configuration that getenv looks up.
type Factory func(getenv func(string) string) (Provider, error)

// Registry registers the driver of every supported secret provider by name.
type Registry map[string]Factory

// New creates the provider called name. Without a name, secret management is
// disabled and the returned provider fails with ErrNotConfigured.
//
//nolint:ireturn // Providers are pluggable.
func (r Registry) New(name string, getenv func(string) string) (Provider, error) {
	if name == "" {
		return Unconfigured{}, nil
	}

	factory, ok := r[name]
	if !ok {
		names := make([]string, 0, len(r))
		for registered := range r {
			names = append(names, registered)
		}

		slices.Sort(names)

		return nil, fmt.Errorf("%w %q, supported are: %s", ErrUnknownProvider, name, strings.Join(names, ", "))
	}

	provider, err := factory(getenv)
	if err != nil {
		return nil, fmt.Errorf("failed to configure secret provider %q: %w", name, err)
	}

	return provider, nil
}

// Unconfigured stores no secrets, as no secret provider is configured.
type Unconfigured struct{}

// Name implements Provider.
func (Unconfigured) Name() string {
	return ""
}

// List implements Provider.
func (Unconfigured) List(context.Context, Scope) ([]Entry, error) {
	return nil, ErrNotConfigured
}

// ListAll implements Provider.
func (Unconfigured) ListAll(context.Context, string) (map[string][]Entry, error) {
	return nil, ErrNotConfigured
}

// Get implements Provider.
func (Unconfigured) Get(context.Context, Scope, string) (Entry, error) {
	return Entry{}, ErrNotConfigured
}

// Set implements Provider.
func (Unconfigured) Set(context.Context, Scope, string, string) (Entry, error) {
	return Entry{}, ErrNotConfigured
}

// Delete implements Provider.
func (Unconfigured) Delete(context.Context, Scope, string) (Entry, error) {
	return Entry{}, ErrNotConfigured
}
