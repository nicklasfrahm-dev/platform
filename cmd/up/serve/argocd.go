package serve

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/argocd"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret/infisical"
)

// argoCDTimeout bounds every request to a webhook of ArgoCD.
const argoCDTimeout = 10 * time.Second

// argoCDEnabled reports whether the pushes of the GitHub App are forwarded to
// ArgoCD, which requires that up receives webhooks, has a token for the
// gateways and a secret provider to read the secrets that sign the webhooks
// from.
func argoCDEnabled(cfg *config, secretService *secret.Service) bool {
	return cfg.GitHubWebhookSecret != nil && cfg.ArgoCDTokenFile != "" && secretService.Enabled()
}

// newArgoCDNotifier creates the notifier that forwards the pushes of the
// GitHub App to the ArgoCD instances of the clusters they affect, or nil if
// that is not enabled.
func newArgoCDNotifier(
	cfg *config,
	configService *configuration.Service,
	secretService *secret.Service,
	logger *slog.Logger,
) *argocd.Notifier {
	if !argoCDEnabled(cfg, secretService) {
		return nil
	}

	return argocd.NewNotifier(argocd.Options{
		Source: configService,
		// The kubelet renews the projected token, which is read for every
		// push.
		Tokens:  infisical.FileTokenSource{Path: cfg.ArgoCDTokenFile},
		Secrets: serviceSecrets{secrets: secretService},
		Client:  &http.Client{Timeout: argoCDTimeout},
		Logger:  logger,
	})
}

// serviceSecrets reads the values of the secrets of services.
type serviceSecrets struct {
	secrets *secret.Service
}

// Secret implements argocd.SecretSource.
func (s serviceSecrets) Secret(ctx context.Context, service, environment, key string) (string, error) {
	found, err := s.secrets.Get(ctx, service, environment, key)
	if err != nil {
		return "", fmt.Errorf("failed to read secret %s: %w", key, err)
	}

	return found.Spec.Value, nil
}
