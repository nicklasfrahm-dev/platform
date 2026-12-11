// Package secret implements the secret domain: the secrets of services in
// their environments. up proxies them to a pluggable secret provider, such as
// Infisical, from which the External Secrets Operator syncs them into the
// clusters. The provider is the source of truth: up keeps no secrets and
// announces changes made through up and in the provider itself alike.
package secret

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/auth"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/pubsub"
)

const (
	// KindSecret is the kind of secret resources.
	KindSecret = "Secret"
	// KindSecretList is the kind of lists of secrets.
	KindSecretList = "SecretList"

	// MaxKeyLength is the maximum length of a key.
	MaxKeyLength = 256
	// MaxValueSize is the maximum size of a value in bytes. Kubernetes
	// limits a whole Secret to 1MiB, so values are kept well below that.
	MaxValueSize = 64 << 10
)

var (
	// ErrInvalid is returned if a key or value is invalid.
	ErrInvalid = errors.New("invalid secret")
	// ErrNotDeployed is returned if a service has no instance in an
	// environment, so that there is no tenant to store its secrets for.
	ErrNotDeployed = errors.New("service is not deployed to environment")
	// ErrAmbiguous is returned if a service is deployed to several tenants of
	// an environment, which would need separate secrets.
	ErrAmbiguous = errors.New("service is deployed to several tenants of environment")
)

// keyPattern matches environment variable names in upper case.
var keyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// ValidateKey checks that key is an environment variable name in upper case:
// letters, digits and underscores, starting with a letter.
func ValidateKey(key string) error {
	if len(key) > MaxKeyLength {
		return fmt.Errorf("%w: key is longer than %d characters", ErrInvalid, MaxKeyLength)
	}

	if !keyPattern.MatchString(key) {
		return fmt.Errorf("%w: key %q must consist of upper case letters, digits and underscores "+
			"and start with a letter, such as DATABASE_URL", ErrInvalid, key)
	}

	return nil
}

// InstanceLister lists the instances of services.
type InstanceLister interface {
	Instances(ctx context.Context, name string) (service.InstanceList, error)
	AllInstances(ctx context.Context) (service.InstanceList, error)
}

// Option configures a Service.
type Option func(*Service)

// WithPublisher publishes the changes of secrets to publisher, so that all
// replicas notice them.
func WithPublisher(publisher eventbus.Publisher) Option {
	return func(s *Service) {
		s.publisher = publisher
	}
}

// Service proxies the secrets of services to a secret provider.
type Service struct {
	provider  Provider
	instances InstanceLister
	logger    *slog.Logger
	publisher eventbus.Publisher
	now       func() time.Time
	// changes notifies subscribers whenever secrets may have changed.
	changes *pubsub.Broker[struct{}]

	// syncMu guards the secrets as last read from the provider, which Sync
	// compares with the provider to notice changes.
	syncMu   sync.Mutex
	synced   map[secretRef]syncedSecret
	syncedAt time.Time
}

// NewService creates a service that stores secrets with provider. The
// tenants of services are resolved from their instances.
func NewService(provider Provider, instances InstanceLister, logger *slog.Logger, opts ...Option) *Service {
	secrets := &Service{
		provider:  provider,
		instances: instances,
		logger:    logger,
		now:       time.Now,
		changes:   pubsub.NewBroker[struct{}](),
	}

	for _, opt := range opts {
		opt(secrets)
	}

	return secrets
}

// Enabled reports whether a secret provider is configured.
func (s *Service) Enabled() bool {
	return s.provider.Name() != ""
}

// Subscribe notifies the subscriber whenever secrets may have changed.
func (s *Service) Subscribe() (<-chan struct{}, func()) {
	return s.changes.Subscribe()
}

// Invalidate notifies the subscribers that secrets may have changed, such as
// when another replica changed one.
func (s *Service) Invalidate() {
	s.changes.Publish(struct{}{})
}

// List returns the secrets of a service in an environment sorted by key,
// without their values.
func (s *Service) List(ctx context.Context, name, environment string) (SecretList, error) {
	scope, tenant, err := s.scope(ctx, name, environment)
	if err != nil {
		return SecretList{}, err
	}

	entries, err := s.provider.List(ctx, scope)
	if err != nil {
		return SecretList{}, err //nolint:wrapcheck // Providers wrap their errors.
	}

	slices.SortFunc(entries, func(a, b Entry) int { return compareKeys(a.Key, b.Key) })

	items := make([]Secret, 0, len(entries))
	for _, entry := range entries {
		entry.Value = ""
		items = append(items, s.newSecret(name, environment, tenant, scope, entry))
	}

	return SecretList{
		APIVersion: meta.APIVersion,
		Kind:       KindSecretList,
		Metadata:   meta.ListMeta{},
		Items:      items,
	}, nil
}

// Get returns a secret with its value. Every read is logged with the user.
func (s *Service) Get(ctx context.Context, name, environment, key string) (Secret, error) {
	err := ValidateKey(key)
	if err != nil {
		return Secret{}, err
	}

	scope, tenant, err := s.scope(ctx, name, environment)
	if err != nil {
		return Secret{}, err
	}

	entry, err := s.provider.Get(ctx, scope, key)
	if err != nil {
		return Secret{}, err //nolint:wrapcheck // Providers wrap their errors.
	}

	s.audit(ctx, "Read secret", name, environment, key)

	return s.newSecret(name, environment, tenant, scope, entry), nil
}

// Set creates or updates a secret and returns it without its value.
func (s *Service) Set(ctx context.Context, name, environment, key, value string) (Secret, error) {
	err := ValidateKey(key)
	if err != nil {
		return Secret{}, err
	}

	if len(value) > MaxValueSize {
		return Secret{}, fmt.Errorf("%w: value is larger than %d bytes", ErrInvalid, MaxValueSize)
	}

	scope, tenant, err := s.scope(ctx, name, environment)
	if err != nil {
		return Secret{}, err
	}

	entry, err := s.provider.Set(ctx, scope, key, value)
	if err != nil {
		return Secret{}, err //nolint:wrapcheck // Providers wrap their errors.
	}

	s.audit(ctx, "Set secret", name, environment, key)

	entry.Key = key
	s.changed(ctx, EventSet, name, environment, entry)

	entry.Value = ""

	return s.newSecret(name, environment, tenant, scope, entry), nil
}

// Delete deletes a secret.
func (s *Service) Delete(ctx context.Context, name, environment, key string) error {
	err := ValidateKey(key)
	if err != nil {
		return err
	}

	scope, _, err := s.scope(ctx, name, environment)
	if err != nil {
		return err
	}

	entry, err := s.provider.Delete(ctx, scope, key)
	if err != nil {
		return err //nolint:wrapcheck // Providers wrap their errors.
	}

	s.audit(ctx, "Deleted secret", name, environment, key)

	entry.Key = key
	s.changed(ctx, EventDeleted, name, environment, entry)

	return nil
}

// scope resolves where the secrets of a service in an environment are
// stored: in the folder /<tenant>/<service> of the environment, where the
// tenant is the one of the instances of the service in the environment.
func (s *Service) scope(ctx context.Context, name, environment string) (Scope, string, error) {
	if !s.Enabled() {
		return Scope{}, "", ErrNotConfigured
	}

	instances, err := s.instances.Instances(ctx, name)
	if err != nil {
		return Scope{}, "", err //nolint:wrapcheck // The service domain wraps its errors.
	}

	tenants := make([]string, 0, len(instances.Items))
	for _, instance := range instances.Items {
		if instance.Status.Environment == environment {
			tenants = append(tenants, instance.Spec.Tenant)
		}
	}

	slices.Sort(tenants)
	tenants = slices.Compact(tenants)

	switch len(tenants) {
	case 0:
		return Scope{}, "", fmt.Errorf("%w: %s has no instance in %q", ErrNotDeployed, name, environment)
	case 1:
		return Scope{Environment: environment, Path: "/" + tenants[0] + "/" + name}, tenants[0], nil
	default:
		return Scope{}, "", fmt.Errorf("%w: %s is deployed to the tenants %q of %q",
			ErrAmbiguous, name, tenants, environment)
	}
}

// audit logs an access to a secret with the user, but never its value.
func (s *Service) audit(ctx context.Context, msg, name, environment, key string) {
	attrs := []any{
		slog.String("service", name),
		slog.String("environment", environment),
		slog.String("key", key),
		slog.String("provider", s.provider.Name()),
	}

	if user, ok := auth.FromContext(ctx); ok {
		attrs = append(attrs, slog.String("subject", user.Subject), slog.String("email", user.Email))
	}

	s.logger.InfoContext(ctx, msg, attrs...)
}

// changed notifies the subscribers of this replica and publishes the change
// of the secret entry to the other replicas on a best-effort basis: the
// change was already stored, so a failed event only delays the pages of
// other replicas.
func (s *Service) changed(ctx context.Context, eventType, name, environment string, entry Entry) {
	s.Invalidate()

	if s.publisher == nil {
		return
	}

	key := entry.Key

	data := EventData{Service: name, Environment: environment, Key: key, Version: entry.Version}
	if user, ok := auth.FromContext(ctx); ok {
		data.Actor = user.Subject
	}

	evt, err := NewEvent(eventType, data, entry, s.now())
	if err == nil {
		err = s.publisher.Publish(context.WithoutCancel(ctx), evt)
	}

	if err != nil {
		s.logger.WarnContext(ctx, "Failed to publish secret event",
			slog.String("type", eventType),
			slog.String("service", name),
			slog.String("environment", environment),
			slog.String("key", key),
			slog.Any("error", err),
		)
	}
}

func (s *Service) newSecret(name, environment, tenant string, scope Scope, entry Entry) Secret {
	return Secret{
		APIVersion: meta.APIVersion,
		Kind:       KindSecret,
		Metadata:   meta.Object(entry.Key, ""),
		Spec: SecretSpec{
			Service:     name,
			Environment: environment,
			Value:       entry.Value,
		},
		Status: SecretStatus{
			Tenant:    tenant,
			Path:      scope.Path,
			Provider:  s.provider.Name(),
			Version:   entry.Version,
			UpdatedAt: entry.UpdatedAt,
		},
	}
}

func compareKeys(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}
