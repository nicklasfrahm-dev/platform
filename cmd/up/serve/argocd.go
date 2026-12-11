package serve

import (
	"log/slog"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/argocd"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret/infisical"
	"github.com/nicklasfrahm-dev/platform/pkg/telemetry"
)

// argoCDTimeout bounds every request to a webhook of ArgoCD.
const argoCDTimeout = 10 * time.Second

// argoCDEnabled reports whether the pushes of the GitHub App are forwarded to
// ArgoCD, which requires that up receives webhooks and has a token for the
// gateways in front of the webhooks of ArgoCD.
func argoCDEnabled(cfg *config) bool {
	return cfg.GitHubWebhookSecret != nil && cfg.ArgoCDTokenFile != ""
}

// newArgoCDNotifier creates the notifier that forwards the pushes of the
// GitHub App to the ArgoCD instances of the clusters they affect, or nil if
// that is not enabled.
func newArgoCDNotifier(cfg *config, configService *configuration.Service, logger *slog.Logger) *argocd.Notifier {
	if !argoCDEnabled(cfg) {
		return nil
	}

	return argocd.NewNotifier(argocd.Options{
		Source: configService,
		// The kubelet renews the projected token, which is read for every
		// push.
		Tokens: infisical.FileTokenSource{Path: cfg.ArgoCDTokenFile},
		Client: telemetry.NewHTTPClient(argoCDTimeout),
		Logger: logger,
	})
}
