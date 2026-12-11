package argocd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
	"github.com/nicklasfrahm-dev/platform/pkg/webhook"
)

const (
	// ServerPath is where argocd-server receives webhooks, which refresh the
	// applications.
	ServerPath = "/api/webhook"
	// ApplicationSetPath is where the gateway forwards webhooks to the
	// applicationset-controller, which refreshes the Git generators, so that
	// added or removed release files create or delete applications.
	ApplicationSetPath = "/api/webhook/applicationset"

	// chartName is the chart that deploys ArgoCD.
	chartName = "argocd"
	// clustersDir contains the release files of the clusters at
	// <cluster>/<tenant>/<service>.yml.
	clustersDir = "deploy/clusters"
	// maxResponse is how much of a response is read to reuse the connection.
	maxResponse = 64 << 10
)

var (
	// ErrRejected is returned if a webhook of ArgoCD does not accept a push.
	ErrRejected = errors.New("webhook rejected push")
	// ErrNoDomain is returned if a cluster with an ArgoCD instance has no
	// meta.yaml with a domain, which its URL is derived from.
	ErrNoDomain = errors.New("cluster has no domain")
	// ErrEmptySecret is returned if the secret that signs the webhooks of an
	// environment is empty, as ArgoCD would not verify the signature.
	ErrEmptySecret = errors.New("webhook secret is empty")
)

// SecretKey is the key of the secret of the ArgoCD service in every
// environment that signs the webhooks, which webhook.github.secret of ArgoCD
// references in the Secret <release name>-secrets.
const SecretKey = "WEBHOOK_GITHUB_SECRET" //nolint:gosec // The key of the secret, not its value.

// TokenSource provides the token that authenticates up to the gateway in
// front of the webhooks.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// SecretSource provides the secrets of services, such as the secret that
// signs the webhooks of the ArgoCD service in an environment.
type SecretSource interface {
	Secret(ctx context.Context, service, environment, key string) (string, error)
}

// ConfigurationSource serves the configuration repository at a revision.
type ConfigurationSource interface {
	Sync(ctx context.Context, target configuration.Revision) (configuration.Revision, error)
	Snapshot(ctx context.Context) (*configuration.Snapshot, error)
}

// Target is the ArgoCD instance of a cluster.
type Target struct {
	// Cluster is the name of the cluster, such as prd-cph02.
	Cluster string
	// Environment is the environment of the cluster, such as prd.
	Environment string
	// Service is the name of the release that deploys ArgoCD, whose
	// secrets hold the secret that signs the webhooks.
	Service string
	// URL is the URL of ArgoCD, https://argocd.<location>.<domain>.
	URL string
}

// Targets returns the ArgoCD instances of the clusters that a push affects,
// sorted by cluster. A cluster has an ArgoCD instance if it deploys the
// argocd chart, which is served at https://argocd.<location>.<domain> with
// the domain in the meta.yaml of the location. A push affects a cluster if
// it changed a file in the cluster's directory in deploy/clusters or a value
// file of one of its releases. If GitHub did not list all files of the push,
// it affects all clusters. Clusters without a domain are skipped and
// reported with ErrNoDomain.
func Targets(fsys fs.FS, push Push) ([]Target, error) {
	releases, err := service.ReadReleases(fsys)
	if err != nil {
		return nil, fmt.Errorf("failed to read releases: %w", err)
	}

	metas, err := cluster.ReadMetas(fsys)
	if err != nil {
		return nil, fmt.Errorf("failed to read clusters: %w", err)
	}

	domains := make(map[string]string, len(metas))
	for _, meta := range metas {
		domains[meta.Dir] = meta.Domain
	}

	byCluster := make(map[string][]service.Release)
	for _, release := range releases {
		byCluster[release.Cluster] = append(byCluster[release.Cluster], release)
	}

	var (
		targets []Target
		errs    []error
	)

	for name, clusterReleases := range byCluster {
		argocd := slices.IndexFunc(clusterReleases, deploysArgoCD)
		if argocd < 0 || !push.Truncated && !affects(name, clusterReleases, push.Files) {
			continue
		}

		// Cluster names have the form <environment>-<location>.
		environment, _, _ := strings.Cut(name, "-")
		location := name[strings.LastIndex(name, "-")+1:]

		domain := domains[location]
		if domain == "" {
			errs = append(errs, fmt.Errorf("%w: %s", ErrNoDomain, name))

			continue
		}

		targets = append(targets, Target{
			Cluster:     name,
			Environment: environment,
			Service:     clusterReleases[argocd].Service,
			URL:         "https://argocd." + location + "." + domain,
		})
	}

	slices.SortFunc(targets, func(a, b Target) int { return strings.Compare(a.Cluster, b.Cluster) })

	return targets, errors.Join(errs...)
}

// deploysArgoCD reports whether a release deploys ArgoCD.
func deploysArgoCD(release service.Release) bool {
	return release.Chart.Name == chartName
}

// affects reports whether any of the files is in the directory of the
// cluster, such as an added or removed release file, or a value file of one
// of its releases.
func affects(name string, releases []service.Release, files []string) bool {
	dir := path.Join(clustersDir, name) + "/"

	for _, file := range files {
		if strings.HasPrefix(file, dir) {
			return true
		}
	}

	for _, release := range releases {
		for _, layer := range release.Layers() {
			if _, found := slices.BinarySearch(files, layer); found {
				return true
			}
		}
	}

	return false
}

// Options configure a Notifier.
type Options struct {
	// Source resolves the clusters a push affects.
	Source ConfigurationSource
	// Tokens authenticate up to the gateway in front of the webhooks.
	Tokens TokenSource
	// Secrets provide the secrets that sign the webhooks, which ArgoCD
	// verifies.
	Secrets SecretSource
	// Client sends the webhooks.
	Client *http.Client
	Logger *slog.Logger
}

// Notifier notifies the ArgoCD instances of the clusters about pushes.
type Notifier struct {
	opts Options
}

// NewNotifier creates a notifier.
func NewNotifier(opts Options) *Notifier {
	return &Notifier{opts: opts}
}

// Handle implements eventbus.Handler. Once the pushed commit is served, it
// sends the push to the webhooks of argocd-server and the
// applicationset-controller of every cluster the push affects, signed with
// the secret of the cluster's environment.
func (n *Notifier) Handle(ctx context.Context, evt event.Event) error {
	push, err := PushFromEvent(evt)
	if err != nil {
		return err
	}

	_, err = n.opts.Source.Sync(ctx, configuration.Revision{
		Repository:  push.Repository,
		Branch:      push.Branch,
		Commit:      push.After,
		CommittedAt: push.CommittedAt,
	})
	if err != nil {
		return fmt.Errorf("failed to sync revision %s: %w", push.After, err)
	}

	snapshot, err := n.opts.Source.Snapshot(ctx)
	if err != nil {
		return fmt.Errorf("failed to get configuration: %w", err)
	}

	targets, targetErr := Targets(snapshot.FS, push)
	if len(targets) == 0 {
		return targetErr
	}

	token, err := n.opts.Tokens.Token(ctx)
	if err != nil {
		return fmt.Errorf("failed to get token: %w", err)
	}

	body, err := json.Marshal(gitHubPayload(push))
	if err != nil {
		return fmt.Errorf("failed to encode push: %w", err)
	}

	errs := []error{targetErr}

	for _, target := range targets {
		err := n.notify(ctx, target, token, body)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to notify ArgoCD of %s: %w", target.Cluster, err))

			continue
		}

		n.opts.Logger.InfoContext(ctx, "Notified ArgoCD of push",
			slog.String("cluster", target.Cluster),
			slog.String("commit", push.After),
		)
	}

	return errors.Join(errs...)
}

// notify sends the push to both webhooks of a target, signed with the secret
// of its environment.
func (n *Notifier) notify(ctx context.Context, target Target, token string, body []byte) error {
	secret, err := n.opts.Secrets.Secret(ctx, target.Service, target.Environment, SecretKey)
	if err != nil {
		return fmt.Errorf("failed to get webhook secret of %s in %s: %w", target.Service, target.Environment, err)
	}

	if secret == "" {
		return fmt.Errorf("%w: %s in %s", ErrEmptySecret, target.Service, target.Environment)
	}

	signature := webhook.Sign([]byte(secret), body)

	return errors.Join(
		n.post(ctx, target.URL+ServerPath, token, signature, body),
		n.post(ctx, target.URL+ApplicationSetPath, token, signature, body),
	)
}

// post sends the push to a webhook as GitHub would, with the token for the
// gateway.
func (n *Notifier) post(ctx context.Context, url, token, signature string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Github-Event", "push")
	req.Header.Set("X-Hub-Signature-256", signature)

	resp, err := n.opts.Client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send push to %s: %w", url, err)
	}

	defer func() { _ = resp.Body.Close() }()

	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponse))

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("%w: %s responded with %s", ErrRejected, url, resp.Status)
	}

	return nil
}
