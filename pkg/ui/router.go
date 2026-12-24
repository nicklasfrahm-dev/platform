// Package ui serves the web interface at /app/. Pages are rendered with templ
// and contain no data: htmx connects every page to an event stream that
// pushes rendered fragments whenever the data the page shows changes, as
// announced by the event bus.
package ui

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/a-h/templ"
	"github.com/nicklasfrahm-dev/platform/pkg/auth"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/chart"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/machine"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/vulnerability"
	"github.com/nicklasfrahm-dev/platform/pkg/selfupdate"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/components"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/pages"
)

// DefaultHeartbeat is the default interval of stream heartbeats.
const DefaultHeartbeat = 15 * time.Second

// ConfigurationService provides the configuration repository.
type ConfigurationService interface {
	Snapshot(ctx context.Context) (*configuration.Snapshot, error)
	Subscribe() (<-chan configuration.Revision, func())
}

// ServiceService provides services.
type ServiceService interface {
	List(ctx context.Context) (service.ServiceList, error)
	Get(ctx context.Context, name string) (service.Resource, error)
	Instances(ctx context.Context, name string) (service.InstanceList, error)
	AllInstances(ctx context.Context) (service.InstanceList, error)
}

// ChartService provides charts.
type ChartService interface {
	List(ctx context.Context) (chart.ChartList, error)
	Get(ctx context.Context, name string) (chart.Chart, error)
}

// ClusterService provides clusters.
type ClusterService interface {
	List(ctx context.Context) (cluster.ClusterList, error)
	Get(ctx context.Context, name string) (cluster.Cluster, error)
}

// MachineService provides machines.
type MachineService interface {
	List(ctx context.Context) (machine.MachineList, error)
	Get(ctx context.Context, name string) (machine.Machine, error)
}

// TaskService provides tasks.
type TaskService interface {
	Enabled() bool
	List(ctx context.Context) (task.TaskList, error)
	Get(ctx context.Context, id string) (task.Task, error)
	Create(ctx context.Context, spec task.TaskSpec) (task.Task, error)
	// Retry creates a new task with the spec of a failed task.
	Retry(ctx context.Context, id string) (task.Task, error)
	// Delete deletes a task that ended, so that it is no longer listed.
	Delete(ctx context.Context, id string) error
	// Outdated returns the open pull requests with auto-merge that could
	// not be brought up to date with the base branch.
	Outdated() []task.PullRequest
	// Subscribe notifies the subscriber whenever tasks may have changed.
	Subscribe() (<-chan struct{}, func())
}

// ArtifactService provides the artifacts of the registry.
type ArtifactService interface {
	List(ctx context.Context) (registry.ArtifactList, error)
	Get(ctx context.Context, name string) (registry.Artifact, error)
	Versions(ctx context.Context, name string) (registry.ArtifactVersionList, error)
	// Subscribe notifies the subscriber whenever published versions were
	// cached.
	Subscribe() (<-chan struct{}, func())
}

// ScanService provides the vulnerability scans of the images in the
// registry.
type ScanService interface {
	Scans(ctx context.Context, name string) (vulnerability.ScanList, error)
	Vulnerabilities(ctx context.Context, name, digest string, limit int, token string, fixed *bool) (
		vulnerability.VulnerabilityList, error)
	// Subscribe notifies the subscriber whenever scans may have changed.
	Subscribe() (<-chan struct{}, func())
}

// SecretService provides the secrets of services and the secret bundles of
// clusters.
type SecretService interface {
	// Enabled reports whether a secret provider is configured.
	Enabled() bool
	List(ctx context.Context, name, environment string) (secret.SecretList, error)
	Get(ctx context.Context, name, environment, key string) (secret.Secret, error)
	GetClusterSecretBundle(ctx context.Context, name string) (secret.ClusterSecretBundle, error)
	// Subscribe notifies the subscriber whenever secrets may have changed.
	Subscribe() (<-chan struct{}, func())
}

// ReleaseService provides the stable releases of the platform repository,
// the highest version first.
type ReleaseService interface {
	Stable(ctx context.Context) ([]selfupdate.Release, error)
}

// CacheService announces refreshes of the cached resources.
type CacheService interface {
	// Subscribe notifies the subscriber whenever cached resources were
	// refreshed by any replica.
	Subscribe() (<-chan struct{}, func())
}

// Services are the domain services the web interface renders.
type Services struct {
	Configuration ConfigurationService
	Services      ServiceService
	Charts        ChartService
	Clusters      ClusterService
	Machines      MachineService
	Tasks         TaskService
	Artifacts     ArtifactService
	// Policies is optional; without it, the registry shows no cleanup
	// policies.
	Policies registry.PolicyService
	// Scans is optional; without it, artifacts show no vulnerabilities.
	Scans    ScanService
	Secrets  SecretService
	Releases ReleaseService
	// Caches is optional; without it, pages only show refreshed resources
	// once the configuration changes.
	Caches CacheService
}

// Router serves the web interface.
type Router struct {
	config    ConfigurationService
	services  ServiceService
	charts    ChartService
	clusters  ClusterService
	machines  MachineService
	tasks     TaskService
	artifacts ArtifactService
	policies  registry.PolicyService
	scans     ScanService
	secrets   SecretService
	releases  ReleaseService
	caches    CacheService
	logger    *slog.Logger
	heartbeat time.Duration
	closed    chan struct{}
	closeOnce sync.Once
}

// NewRouter creates a router for the web interface.
func NewRouter(services Services, logger *slog.Logger, heartbeat time.Duration) *Router {
	return &Router{
		config:    services.Configuration,
		services:  services.Services,
		charts:    services.Charts,
		clusters:  services.Clusters,
		machines:  services.Machines,
		tasks:     services.Tasks,
		artifacts: services.Artifacts,
		policies:  services.Policies,
		scans:     services.Scans,
		secrets:   services.Secrets,
		releases:  services.Releases,
		caches:    services.Caches,
		logger:    logger,
		heartbeat: heartbeat,
		closed:    make(chan struct{}),
	}
}

// Close ends all event streams, so that they do not block a graceful
// shutdown. Clients reconnect to another instance. It is safe to call Close
// multiple times.
func (r *Router) Close() {
	r.closeOnce.Do(func() { close(r.closed) })
}

// Register registers the pages, event streams, assets and the API reference
// on mux.
func (r *Router) Register(mux *http.ServeMux) {
	static, err := fs.Sub(staticFiles, "static")
	if err != nil {
		// The directory is embedded at compile time, so this cannot fail.
		panic(err)
	}

	assets, err := staticHandler(static)
	if err != nil {
		// The files are embedded at compile time, so this cannot fail.
		panic(err)
	}

	mux.Handle("GET /app/static/", http.StripPrefix("/app/static/", assets))
	mux.HandleFunc("GET /{$}", landing)
	mux.Handle("GET /app", http.RedirectHandler("/app/", http.StatusMovedPermanently))

	mux.HandleFunc("GET /app/{$}", page(func(*http.Request) templ.Component { return pages.Overview() }))
	// The overview lists the tasks without auto-merge and the outdated pull
	// requests with auto-merge among its to dos.
	mux.HandleFunc("GET /app/events/overview", r.stream(r.overview, r.cacheChanges, r.taskChanges))

	mux.HandleFunc("GET "+components.SearchURL, r.search)

	mux.HandleFunc("GET /app/services", page(func(*http.Request) templ.Component { return pages.Services() }))
	mux.HandleFunc("GET /app/events/services", r.stream(r.serviceList, r.cacheChanges))

	r.registerService(mux)

	mux.HandleFunc("GET /app/clusters", page(func(*http.Request) templ.Component { return pages.Clusters() }))
	mux.HandleFunc("GET /app/events/clusters", r.stream(r.clusterList, r.cacheChanges))

	r.registerCluster(mux)

	mux.HandleFunc("GET /app/machines", page(func(*http.Request) templ.Component { return pages.Machines() }))
	mux.HandleFunc("GET /app/events/machines", r.stream(r.machineList, r.cacheChanges))

	r.registerMachine(mux)

	// The settings are stored in the browser, so their stream only keeps the
	// revision in the sidebar current.
	mux.HandleFunc("GET /app/settings", page(func(*http.Request) templ.Component { return pages.Settings() }))
	mux.HandleFunc("GET /app/events/settings", r.stream(noFragments))

	mux.HandleFunc("GET /app/charts", page(func(*http.Request) templ.Component { return pages.Charts() }))
	mux.HandleFunc("GET /app/events/charts", r.stream(r.chartList, r.cacheChanges))

	mux.HandleFunc("GET /app/charts/{name}", page(func(req *http.Request) templ.Component {
		return pages.Chart(req.PathValue("name"))
	}))
	// Charts link the tasks upgrading and releasing them.
	mux.HandleFunc("GET /app/events/charts/{name}", r.stream(r.chartDetail, r.cacheChanges, r.taskChanges))

	r.registerTasks(mux)

	r.registerRegistry(mux)

	registerDocs(mux)

	mux.HandleFunc("GET /app/release-notes", page(func(*http.Request) templ.Component { return pages.ReleaseNotes() }))
	mux.HandleFunc("GET /app/events/release-notes", r.stream(r.releaseNotes))
}

// registerService registers the page of a service. Its secrets change
// outside of the configuration, so its stream also renders them again
// whenever they changed. Their values are revealed one at a time and masked
// again on request, and copied without being revealed.
func (r *Router) registerService(mux *http.ServeMux) {
	mux.HandleFunc("GET /app/services/{name}", page(func(req *http.Request) templ.Component {
		return pages.Service(req.PathValue("name"), req.URL.Query().Get(components.TabParam))
	}))
	mux.HandleFunc("GET /app/events/services/{name}", r.stream(r.serviceDetail, r.cacheChanges, r.secretChanges))
	mux.Handle("POST /app/services/{name}/secrets/{environment}/{key}/reveal",
		http.NewCrossOriginProtection().Handler(http.HandlerFunc(r.revealSecret)))
	mux.HandleFunc("GET /app/services/{name}/secrets/{environment}/{key}/mask", maskSecret)
	mux.Handle("POST /app/services/{name}/secrets/{environment}/{key}/value",
		http.NewCrossOriginProtection().Handler(http.HandlerFunc(r.secretValue)))
}

// registerMachine registers the page of a machine and its asset label, which
// is posted to with the contact lines that the browser stores.
func (r *Router) registerMachine(mux *http.ServeMux) {
	mux.HandleFunc("GET /app/machines/{name}", page(func(req *http.Request) templ.Component {
		return pages.Machine(req.PathValue("name"))
	}))
	mux.HandleFunc("GET /app/events/machines/{name}", r.stream(r.machineDetail, r.cacheChanges))
	mux.HandleFunc("GET /app/machines/{name}/label.png", r.machineLabel)
	mux.Handle("POST /app/machines/{name}/label.png",
		http.NewCrossOriginProtection().Handler(http.HandlerFunc(r.machineLabel)))
}

// registerCluster registers the page of a cluster. Its secret bundle is
// revealed and masked again on request, and copied without being revealed.
func (r *Router) registerCluster(mux *http.ServeMux) {
	mux.HandleFunc("GET /app/clusters/{name}", page(func(req *http.Request) templ.Component {
		return pages.Cluster(req.PathValue("name"), req.URL.Query().Get(components.TabParam))
	}))
	// Clusters show the progress of their rollout.
	mux.HandleFunc("GET /app/events/clusters/{name}", r.stream(r.clusterDetail, r.cacheChanges, r.taskChanges))
	mux.Handle("POST /app/clusters/{name}/secret-bundle/reveal",
		http.NewCrossOriginProtection().Handler(http.HandlerFunc(r.revealClusterSecretBundle)))
	mux.HandleFunc("GET /app/clusters/{name}/secret-bundle/mask", maskClusterSecretBundle)
	mux.Handle("POST /app/clusters/{name}/secret-bundle/value",
		http.NewCrossOriginProtection().Handler(http.HandlerFunc(r.clusterSecretBundleValue)))
}

// registerTasks registers the task pages. Tasks change when their pull
// requests do, not only with the repository, so their streams also render
// them again whenever they changed.
func (r *Router) registerTasks(mux *http.ServeMux) {
	mux.HandleFunc("GET /app/tasks", page(func(*http.Request) templ.Component { return pages.Tasks() }))
	mux.HandleFunc("GET /app/events/tasks", r.stream(r.taskList, r.taskChanges))
	mux.Handle("POST /app/tasks", http.NewCrossOriginProtection().Handler(http.HandlerFunc(r.createTask)))

	mux.HandleFunc("GET /app/tasks/{id}", page(func(req *http.Request) templ.Component {
		return pages.Task(req.PathValue("id"))
	}))
	// Cleanups show the runs they recorded.
	mux.HandleFunc("GET /app/events/tasks/{id}", r.stream(r.taskDetail, r.taskChanges, r.policyChanges))
	mux.Handle("POST /app/tasks/{id}/retry", http.NewCrossOriginProtection().Handler(http.HandlerFunc(r.retryTask)))
	mux.Handle("POST /app/tasks/{id}/delete", http.NewCrossOriginProtection().Handler(http.HandlerFunc(r.deleteTask)))
}

// registerRegistry registers the pages and event streams of the registry and
// its cleanup policies. The names of artifacts keep their slashes, such as
// /app/registry/images/up.
func (r *Router) registerRegistry(mux *http.ServeMux) {
	mux.HandleFunc("GET /app/registry", page(func(req *http.Request) templ.Component {
		return pages.Registry(req.URL.Query().Get(components.TabParam))
	}))
	// The runs of the cleanup policies show the cleanups before they record
	// them.
	mux.HandleFunc("GET /app/events/registry",
		r.stream(r.artifactList, r.cacheChanges, r.artifactChanges, r.policyChanges, r.cleanupChanges))

	r.registerCleanupPolicies(mux)

	mux.HandleFunc("GET /app/registry/{name...}", page(func(req *http.Request) templ.Component {
		return pages.Artifact(req.PathValue("name"), req.URL.Query())
	}))
	mux.HandleFunc("GET /app/events/registry/{name...}",
		r.stream(r.artifactDetail, r.cacheChanges, r.artifactChanges, r.scanChanges))
}

// landing introduces up to visitors, also after they signed out or failed
// to sign in, and sends signed in users to the overview.
func landing(writer http.ResponseWriter, req *http.Request) {
	if _, ok := auth.FromContext(req.Context()); ok {
		http.Redirect(writer, req, "/app/", http.StatusFound)

		return
	}

	templ.Handler(pages.Landing(req.URL.Query().Get(auth.ReasonParam))).ServeHTTP(writer, req)
}

// page renders a page skeleton.
func page(render func(*http.Request) templ.Component) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		templ.Handler(render(req)).ServeHTTP(w, req)
	}
}

// search renders the entries of the search palette. Resources that cannot be
// listed are left out, so that the palette still finds the others.
func (r *Router) search(writer http.ResponseWriter, req *http.Request) {
	ctx := req.Context()

	services, err := r.services.List(ctx)
	index := components.SearchIndex{Services: searchable(ctx, r.logger, "services", services.Items, err)}

	charts, err := r.charts.List(ctx)
	index.Charts = searchable(ctx, r.logger, "charts", charts.Items, err)

	clusters, err := r.clusters.List(ctx)
	index.Clusters = searchable(ctx, r.logger, "clusters", clusters.Items, err)

	machines, err := r.machines.List(ctx)
	index.Machines = searchable(ctx, r.logger, "machines", machines.Items, err)

	artifacts, err := r.artifacts.List(ctx)
	if !errors.Is(err, registry.ErrNotConfigured) {
		index.Artifacts = searchable(ctx, r.logger, "artifacts", artifacts.Items, err)
	}

	if r.tasks.Enabled() {
		tasks, err := r.tasks.List(ctx)
		index.Tasks = searchable(ctx, r.logger, "tasks", tasks.Items, err)
	}

	templ.Handler(components.SearchResults(index)).ServeHTTP(writer, req)
}

// searchable returns the items of a list for the search palette, or none if
// they could not be listed.
func searchable[T any](ctx context.Context, logger *slog.Logger, kind string, items []T, err error) []T {
	if err != nil {
		logger.WarnContext(ctx, "Failed to list "+kind+" for the search", slog.Any("error", err))

		return nil
	}

	return items
}

func (r *Router) overview(ctx context.Context, _ *http.Request) ([]fragment, error) {
	snapshot, err := r.config.Snapshot(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	services, err := r.services.List(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	charts, err := r.charts.List(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	clusters, err := r.clusters.List(ctx)
	if err != nil {
		r.logger.WarnContext(ctx, "Failed to list clusters", slog.Any("error", err))
	}

	chores := components.NewChores(components.ChoreSources{
		TasksEnabled: r.tasks.Enabled(),
		Tasks:        r.overviewTasks(ctx),
		Outdated:     r.tasks.Outdated(),
		Clusters:     clusters.Items,
		Charts:       charts.Items,
		Instances:    r.overviewInstances(ctx),
	})

	return []fragment{{
		event: "overview",
		component: components.Overview(snapshot.Revision, services.Items, charts.Items,
			components.NewClusterLinks(clusters.Items), chores),
	}}, nil
}

// overviewTasks lists the tasks for the to dos of the overview, which still
// renders without them if they cannot be loaded.
func (r *Router) overviewTasks(ctx context.Context) []task.Task {
	tasks, err := r.tasks.List(ctx)
	if err != nil {
		r.logger.WarnContext(ctx, "Failed to list tasks", slog.Any("error", err))
	}

	return tasks.Items
}

// overviewInstances lists the instances for the to dos of the overview, which
// still renders without them if they cannot be loaded.
func (r *Router) overviewInstances(ctx context.Context) []service.Instance {
	instances, err := r.services.AllInstances(ctx)
	if err != nil {
		r.logger.WarnContext(ctx, "Failed to list instances", slog.Any("error", err))
	}

	return instances.Items
}

// releaseNotes renders the changes of up of every release that has any.
func (r *Router) releaseNotes(ctx context.Context, _ *http.Request) ([]fragment, error) {
	releases, err := r.releases.Stable(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	notes := make([]selfupdate.Release, 0, len(releases))

	for _, release := range releases {
		release.Notes = release.Notes.Scoped(components.ReleaseScope)
		if !release.Notes.Empty() {
			notes = append(notes, release)
		}
	}

	return []fragment{{event: "release-notes", component: components.ReleaseNotes(notes)}}, nil
}

func (r *Router) serviceList(ctx context.Context, _ *http.Request) ([]fragment, error) {
	services, err := r.services.List(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	return []fragment{{event: "services", component: components.ServiceTable(services.Items, r.clusterLinks(ctx))}}, nil
}

func (r *Router) serviceDetail(ctx context.Context, req *http.Request) ([]fragment, error) {
	name := req.PathValue("name")

	svc, err := r.services.Get(ctx, name)
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	instances, err := r.services.Instances(ctx, name)
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	links := r.clusterLinks(ctx)
	secrets := r.serviceSecrets(ctx, name, instances.Items)
	tab := req.URL.Query().Get(components.TabParam)

	return []fragment{
		{event: "service", component: components.ServiceSummary(svc, links)},
		{
			event:     "service-detail",
			component: components.ServiceDetail(name, instances.Items, secrets, tab, links),
		},
	}, nil
}

// serviceSecrets lists the secrets of a service in every environment that
// it is deployed to. Pages still render if the secrets of an environment
// cannot be listed, which they show instead.
func (r *Router) serviceSecrets(
	ctx context.Context,
	name string,
	instances []service.Instance,
) components.ServiceSecrets {
	secrets := components.ServiceSecrets{Enabled: r.secrets.Enabled()}
	if !secrets.Enabled {
		return secrets
	}

	environments := make([]string, 0, len(instances))
	for _, instance := range instances {
		environments = append(environments, instance.Status.Environment)
	}

	slices.Sort(environments)

	for _, environment := range slices.Compact(environments) {
		list, err := r.secrets.List(ctx, name, environment)
		if err != nil {
			r.logger.WarnContext(ctx, "Failed to list secrets",
				slog.String("service", name),
				slog.String("environment", environment),
				slog.Any("error", err),
			)
		}

		secrets.Environments = append(secrets.Environments, components.EnvironmentSecrets{
			Environment: environment,
			Secrets:     list.Items,
			Err:         err,
		})
	}

	return secrets
}

// cacheChanges subscribes to refreshes of the cached resources.
func (r *Router) cacheChanges() (<-chan struct{}, func()) {
	if r.caches == nil {
		return nil, func() {}
	}

	return r.caches.Subscribe()
}

// taskChanges subscribes to changes of tasks.
func (r *Router) taskChanges() (<-chan struct{}, func()) {
	return r.tasks.Subscribe()
}

// secretChanges subscribes to changes of secrets.
func (r *Router) secretChanges() (<-chan struct{}, func()) {
	return r.secrets.Subscribe()
}

// revealSecret renders the value of a secret in place of its mask. Errors are
// swapped in, too, as htmx only swaps successful responses.
func (r *Router) revealSecret(writer http.ResponseWriter, req *http.Request) {
	// The value must not be kept by the browser or any proxy.
	writer.Header().Set("Cache-Control", "no-store")

	revealed, err := r.secrets.Get(req.Context(),
		req.PathValue("name"), req.PathValue("environment"), req.PathValue("key"))
	if err != nil {
		r.logger.WarnContext(req.Context(), "Failed to reveal secret", slog.Any("error", err))
		templ.Handler(components.Alert(err.Error())).ServeHTTP(writer, req)

		return
	}

	templ.Handler(components.RevealedSecret(req.PathValue("name"), req.PathValue("environment"),
		req.PathValue("key"), revealed.Spec.Value)).ServeHTTP(writer, req)
}

// secretValue responds with the value of a secret as plain text, so that a
// masked value is copied without adding it to the page.
func (r *Router) secretValue(writer http.ResponseWriter, req *http.Request) {
	// The value must not be kept by the browser or any proxy.
	writer.Header().Set("Cache-Control", "no-store")

	value, err := r.secrets.Get(req.Context(),
		req.PathValue("name"), req.PathValue("environment"), req.PathValue("key"))
	if err != nil {
		r.logger.WarnContext(req.Context(), "Failed to copy secret", slog.Any("error", err))

		status, ok := secret.ErrorStatus(err)
		if !ok {
			status = http.StatusInternalServerError
		}

		http.Error(writer, err.Error(), status)

		return
	}

	writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(writer, value.Spec.Value)
}

// maskSecret renders the mask of a secret in place of its revealed value, so
// that the value is no longer part of the page.
func maskSecret(writer http.ResponseWriter, req *http.Request) {
	templ.Handler(components.MaskedSecret(req.PathValue("name"), req.PathValue("environment"),
		req.PathValue("key"))).ServeHTTP(writer, req)
}

// clusterLinks links deployed clusters to their cluster pages. Pages still
// render without links if the clusters cannot be loaded.
func (r *Router) clusterLinks(ctx context.Context) components.ClusterLinks {
	clusters, err := r.clusters.List(ctx)
	if err != nil {
		r.logger.WarnContext(ctx, "Failed to link clusters", slog.Any("error", err))

		return components.ClusterLinks{}
	}

	return components.NewClusterLinks(clusters.Items)
}

func (r *Router) clusterList(ctx context.Context, _ *http.Request) ([]fragment, error) {
	clusters, err := r.clusters.List(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	return []fragment{{event: "clusters", component: components.ClusterTable(clusters.Items)}}, nil
}

func (r *Router) clusterDetail(ctx context.Context, req *http.Request) ([]fragment, error) {
	detail, err := r.clusters.Get(ctx, req.PathValue("name"))
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	tab := req.URL.Query().Get(components.TabParam)
	rollout := r.clusterRollout(ctx, detail.Metadata.Name)

	return []fragment{{
		event:     "cluster",
		component: components.ClusterDetail(detail, tab, r.machineNames(ctx), r.secrets.Enabled(), rollout),
	}}, nil
}

// clusterRollout finds the rollout of a cluster in progress, the running one
// before those that are queued, or else its last rollout if it failed, until
// a later one succeeds. Clusters still render without it if the tasks cannot
// be loaded.
func (r *Router) clusterRollout(ctx context.Context, name string) *task.Task {
	tasks, err := r.tasks.List(ctx)
	if err != nil {
		r.logger.WarnContext(ctx, "Failed to find cluster rollout", slog.Any("error", err))

		return nil
	}

	spec := task.TaskSpec{Type: task.TalosRollout, Application: name}

	rollouts := task.InProgress(tasks.Items, spec)
	if len(rollouts) > 0 {
		running := slices.IndexFunc(rollouts, func(t task.Task) bool { return t.Status.Phase == task.TaskPhaseRunning })

		return &rollouts[max(running, 0)]
	}

	var last *task.Task

	for i, rollout := range tasks.Items {
		if task.Overlaps(rollout.Spec, spec) && (last == nil || rollout.Status.CreatedAt.After(last.Status.CreatedAt)) {
			last = &tasks.Items[i]
		}
	}

	if last == nil || last.Status.Phase != task.TaskPhaseFailed {
		return nil
	}

	return last
}

// revealClusterSecretBundle renders the secret bundle of a cluster in place
// of its mask. Errors are swapped in, too, as htmx only swaps successful
// responses.
func (r *Router) revealClusterSecretBundle(writer http.ResponseWriter, req *http.Request) {
	// The value must not be kept by the browser or any proxy.
	writer.Header().Set("Cache-Control", "no-store")

	bundle, err := r.secrets.GetClusterSecretBundle(req.Context(), req.PathValue("name"))
	if errors.Is(err, secret.ErrNotFound) {
		templ.Handler(components.MissingClusterSecretBundle(req.PathValue("name"))).ServeHTTP(writer, req)

		return
	}

	if err != nil {
		r.logger.WarnContext(req.Context(), "Failed to reveal cluster secret bundle", slog.Any("error", err))
		templ.Handler(components.Alert(err.Error())).ServeHTTP(writer, req)

		return
	}

	templ.Handler(components.RevealedClusterSecretBundle(req.PathValue("name"),
		bundle.Spec.Value)).ServeHTTP(writer, req)
}

// clusterSecretBundleValue responds with the secret bundle of a cluster as
// plain text, so that a masked bundle is copied without adding it to the
// page.
func (r *Router) clusterSecretBundleValue(writer http.ResponseWriter, req *http.Request) {
	// The value must not be kept by the browser or any proxy.
	writer.Header().Set("Cache-Control", "no-store")

	bundle, err := r.secrets.GetClusterSecretBundle(req.Context(), req.PathValue("name"))
	if err != nil {
		r.logger.WarnContext(req.Context(), "Failed to copy cluster secret bundle", slog.Any("error", err))

		status, ok := secret.ErrorStatus(err)
		if !ok {
			status = http.StatusInternalServerError
		}

		http.Error(writer, err.Error(), status)

		return
	}

	writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(writer, bundle.Spec.Value)
}

// maskClusterSecretBundle renders the mask of the secret bundle of a cluster
// in place of its revealed value, so that it is no longer part of the page.
func maskClusterSecretBundle(writer http.ResponseWriter, req *http.Request) {
	templ.Handler(components.MaskedClusterSecretBundle(req.PathValue("name"))).ServeHTTP(writer, req)
}

// machineNames lists the defined machines to link cluster nodes to. Pages
// still render without links if the machines cannot be loaded.
func (r *Router) machineNames(ctx context.Context) components.MachineNames {
	machines, err := r.machines.List(ctx)
	if err != nil {
		r.logger.WarnContext(ctx, "Failed to link machines", slog.Any("error", err))

		return components.MachineNames{}
	}

	return components.NewMachineNames(machines.Items)
}

func (r *Router) machineList(ctx context.Context, _ *http.Request) ([]fragment, error) {
	machines, err := r.machines.List(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	return []fragment{{event: "machines", component: components.MachineTable(machines.Items)}}, nil
}

func (r *Router) machineDetail(ctx context.Context, req *http.Request) ([]fragment, error) {
	m, err := r.machines.Get(ctx, req.PathValue("name"))
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	return []fragment{{event: "machine", component: components.MachineDetail(m)}}, nil
}

func (r *Router) chartList(ctx context.Context, _ *http.Request) ([]fragment, error) {
	charts, err := r.charts.List(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	return []fragment{{event: "charts", component: components.ChartTable(charts.Items, r.chartInstances(ctx))}}, nil
}

func (r *Router) chartDetail(ctx context.Context, req *http.Request) ([]fragment, error) {
	detail, err := r.charts.Get(ctx, req.PathValue("name"))
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	upgrade, release := r.chartTasks(ctx, detail)
	release.Instances = r.chartInstances(ctx)[detail.Spec.Name]

	return []fragment{{event: "chart", component: components.ChartDetail(detail, upgrade, release)}}, nil
}

// chartInstances groups all instances by the name of their chart. Charts
// still render without instances if they cannot be loaded.
func (r *Router) chartInstances(ctx context.Context) components.ChartInstances {
	instances, err := r.services.AllInstances(ctx)
	if err != nil {
		r.logger.WarnContext(ctx, "Failed to find chart instances", slog.Any("error", err))

		return components.ChartInstances{}
	}

	return components.NewChartInstances(instances.Items)
}

// chartTasks finds the tasks upgrading the dependencies of a chart and
// releasing it to its instances. Charts still render without them if the
// tasks cannot be loaded.
func (r *Router) chartTasks(
	ctx context.Context,
	detail chart.Chart,
) (components.ChartUpgrade, components.ChartRelease) {
	upgrade := components.ChartUpgrade{Enabled: r.tasks.Enabled()}
	release := components.ChartRelease{Enabled: upgrade.Enabled}

	tasks, err := r.tasks.List(ctx)
	if err != nil {
		r.logger.WarnContext(ctx, "Failed to find chart tasks", slog.Any("error", err))

		return upgrade, release
	}

	upgrades := task.InProgress(tasks.Items, task.TaskSpec{Type: task.ChartUpgrade, Application: detail.Metadata.Name})
	if len(upgrades) > 0 {
		upgrade.Active = &upgrades[0]
	}

	releases := task.InProgress(tasks.Items, task.TaskSpec{Type: task.ChartRelease, Application: detail.Spec.Name})
	if len(releases) > 0 {
		release.Active = &releases[0]
	}

	upgrade.Tasks = slices.Concat(upgrades, releases)

	return upgrade, release
}

func (r *Router) taskList(ctx context.Context, _ *http.Request) ([]fragment, error) {
	tasks, err := r.tasks.List(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	return []fragment{{event: "tasks", component: components.TaskTable(tasks.Items, r.tasks.Enabled())}}, nil
}

func (r *Router) taskDetail(ctx context.Context, req *http.Request) ([]fragment, error) {
	detail, err := r.tasks.Get(ctx, req.PathValue("id"))
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	component := components.TaskDetail(detail, r.tasks.Enabled())
	if detail.Spec.Type == task.RegistryCleanup {
		component = components.CleanupTaskDetail(detail, r.tasks.Enabled(),
			r.cleanupResults(ctx, detail.Metadata.Name))
	}

	return []fragment{
		{event: "task", component: component},
		{event: "title", component: components.TaskTitle(detail)},
	}, nil
}

// createTask creates a task from a form and stays on the page of the object
// the task changes, such as the chart, which then shows the task. Forms
// submitted by htmx receive an empty response that clears a previous error,
// as the event stream of the page already swaps in the task; reloading would
// show the skeletons until the stream reconnects. Their errors are swapped
// into the page; plain forms are redirected or receive the error as text.
func (r *Router) createTask(writer http.ResponseWriter, req *http.Request) {
	htmx := req.Header.Get("Hx-Request") == "true"

	err := req.ParseForm()
	if err != nil {
		http.Error(writer, "Invalid form", http.StatusBadRequest)

		return
	}

	created, err := r.createTaskFromForm(req)
	if err != nil {
		r.logger.WarnContext(req.Context(), "Failed to create task", slog.Any("error", err))
		taskError(writer, req, htmx, err)

		return
	}

	if htmx {
		writer.WriteHeader(http.StatusOK)

		return
	}

	// The URL is a path of the web interface, which escapes the names in it.
	//nolint:gosec // The redirect stays on the web interface.
	http.Redirect(writer, req, string(components.TaskTargetURL(created)), http.StatusSeeOther)
}

// retryTask retries a failed task and shows the new task: htmx navigates to
// it, as the page streams the task it shows, and plain forms are redirected.
// Errors, such as an equal task in progress, are reported like those of
// createTask.
func (r *Router) retryTask(writer http.ResponseWriter, req *http.Request) {
	htmx := req.Header.Get("Hx-Request") == "true"

	retried, err := r.tasks.Retry(req.Context(), req.PathValue("id"))
	if err != nil {
		r.logger.WarnContext(req.Context(), "Failed to retry task",
			slog.String("id", req.PathValue("id")), slog.Any("error", err))
		taskError(writer, req, htmx, err)

		return
	}

	target := string(components.TaskURL(retried.Metadata.Name))

	if htmx {
		writer.Header().Set("Hx-Redirect", target)
		writer.WriteHeader(http.StatusOK)

		return
	}

	http.Redirect(writer, req, target, http.StatusSeeOther)
}

// deleteTask deletes a task that ended. Htmx leaves the page as it is, as its
// event stream renders the tasks without it, and plain forms are redirected
// to the tasks. Errors are reported like those of createTask.
func (r *Router) deleteTask(writer http.ResponseWriter, req *http.Request) {
	htmx := req.Header.Get("Hx-Request") == checked

	err := r.tasks.Delete(req.Context(), req.PathValue("id"))
	if err != nil {
		r.logger.WarnContext(req.Context(), "Failed to delete task",
			slog.String("id", req.PathValue("id")), slog.Any("error", err))
		taskError(writer, req, htmx, err)

		return
	}

	if htmx {
		writer.WriteHeader(http.StatusNoContent)

		return
	}

	http.Redirect(writer, req, components.TasksURL, http.StatusSeeOther)
}

// taskError reports why a task could not be created, retried or deleted: forms
// submitted by htmx receive an alert that is swapped into the page, plain
// forms the error as text with its status.
func taskError(writer http.ResponseWriter, req *http.Request, htmx bool, err error) {
	if htmx {
		templ.Handler(components.Alert(err.Error())).ServeHTTP(writer, req)

		return
	}

	status, ok := task.ErrorStatus(err)
	if !ok {
		status = http.StatusInternalServerError
	}

	http.Error(writer, err.Error(), status)
}

// createTaskFromForm creates the task of a form: its type, its application
// and its targets in their text form, such as cert-manager,dex:image.tag.
func (r *Router) createTaskFromForm(req *http.Request) (task.Task, error) {
	targets, err := task.ParseTargets(req.PostForm.Get("targets"))
	if err != nil {
		return task.Task{}, err //nolint:wrapcheck // Rendered for the user as is.
	}

	return r.tasks.Create(req.Context(), task.TaskSpec{ //nolint:wrapcheck // Rendered for the user as is.
		Type:        task.TaskType(req.PostForm.Get("type")),
		Application: req.PostForm.Get("application"),
		Targets:     targets,
	})
}

// artifactChanges subscribes to published versions of artifacts.
func (r *Router) artifactChanges() (<-chan struct{}, func()) {
	return r.artifacts.Subscribe()
}

// artifactList renders the artifacts, the cleanup policies and their runs in
// the tabs of the registry page.
func (r *Router) artifactList(ctx context.Context, req *http.Request) ([]fragment, error) {
	artifacts, err := r.artifacts.List(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	tab := req.URL.Query().Get(components.TabParam)

	return []fragment{{
		event:     "artifacts",
		component: components.RegistryContent(artifacts.Items, r.registryPolicies(ctx), tab),
	}}, nil
}

func (r *Router) artifactDetail(ctx context.Context, req *http.Request) ([]fragment, error) {
	name := req.PathValue("name")

	artifact, err := r.artifacts.Get(ctx, name)
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	versions, err := r.artifacts.Versions(ctx, name)
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	query := req.URL.Query()
	scans := r.artifactScans(ctx, name, versions.Items, query)

	return []fragment{{
		event:     "artifact",
		component: components.ArtifactDetail(artifact, versions, scans, query.Get(components.TabParam)),
	}}, nil
}

// scanChanges subscribes to changes of the vulnerability scans.
func (r *Router) scanChanges() (<-chan struct{}, func()) {
	if r.scans == nil {
		return nil, func() {}
	}

	return r.scans.Subscribe()
}

// artifactScans loads the scans of an artifact and the page of the
// vulnerabilities of the selected scan that the query selects. Pages still
// render without them if they cannot be loaded.
func (r *Router) artifactScans(
	ctx context.Context,
	name string,
	versions []registry.ArtifactVersion,
	query url.Values,
) components.ArtifactScans {
	if r.scans == nil {
		return components.ArtifactScans{}
	}

	list, err := r.scans.Scans(ctx, name)
	if err != nil {
		r.logger.WarnContext(ctx, "Failed to load scans", slog.String("artifact", name), slog.Any("error", err))

		return components.ArtifactScans{Enabled: true, Err: err}
	}

	scans := components.NewArtifactScans(name, list.Items, versions, query.Get(components.ScanParam))
	scans.Fixed = components.ParseFixed(query.Get(components.FixedParam))

	if scans.Selected == nil || scans.Selected.Status.ScannedAt == nil {
		return scans
	}

	scans.Continue = query.Get(components.ContinueParam)

	scans.Page, err = r.scans.Vulnerabilities(ctx, name, scans.Selected.Metadata.Name, components.PageSize,
		scans.Continue, scans.Fixed)
	if err != nil {
		r.logger.WarnContext(ctx, "Failed to load vulnerabilities", slog.String("artifact", name), slog.Any("error", err))
		scans.Err = err
	}

	return scans
}

func noFragments(context.Context, *http.Request) ([]fragment, error) {
	return nil, nil
}
