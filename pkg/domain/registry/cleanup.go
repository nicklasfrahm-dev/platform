package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

const (
	// DefaultCleanupInterval is how often the cleanup policies are applied:
	// once per day, from midnight UTC.
	DefaultCleanupInterval = 24 * time.Hour
	// DefaultCleanupCheck is how often replicas create the cleanup of the
	// current interval, which only the first one does, so that it runs once
	// per interval even if replicas restart.
	DefaultCleanupCheck = 5 * time.Minute

	// CleanupApplication is the application of all RegistryCleanup tasks,
	// so that they run one after another.
	CleanupApplication = "registry"

	// The steps that a cleanup reports, see planSteps.
	stepDeleteVersions   = "DeleteVersions"
	stepRecordRuns       = "RecordRuns"
	stepRefreshArtifacts = "RefreshArtifacts"
)

// VersionStore reads and deletes the versions of the packages linked to the
// configuration repository.
type VersionStore interface {
	Load(ctx context.Context) (*State, error)
	Versions(ctx context.Context, name string) (*VersionState, error)
	// DeleteVersions starts deleting the versions of the package called name
	// with the IDs, in order and up to the first that fails, as the cleanup
	// called cleanup, unless it started already.
	DeleteVersions(ctx context.Context, cleanup, name string, ids []int64) error
	// AwaitDeletion waits until the cleanup called cleanup tried to delete
	// the versions of the package called name and returns where it shows how.
	AwaitDeletion(ctx context.Context, cleanup, name string) (string, error)
	// VersionExists reports whether a version of a package of owner exists.
	VersionExists(ctx context.Context, owner, name string, id int64) (bool, error)
}

// ArtifactIndex is the index of the artifacts that the registry pages and
// API list, which a cleanup rebuilds once it deleted versions, see Cache.
type ArtifactIndex interface {
	// Refresh rebuilds the artifacts unless they were refreshed after since.
	Refresh(ctx context.Context, since time.Time) (bool, error)
}

// ManifestSource looks up the manifests that an artifact references.
type ManifestSource interface {
	Children(ctx context.Context, repository string, digest string) ([]string, error)
}

// Cleanup executes RegistryCleanup tasks, which apply the cleanup policies to
// the artifacts. The plan records which versions the policies delete, then
// the versions of every artifact are deleted in a step of their own and the
// runs of the policies are recorded, so that a cleanup that is interrupted,
// such as by a restart, resumes after the last artifact it cleaned up
// instead of failing. The runs are recorded as soon as the cleanup starts,
// so that the policies show them in progress. Last, the artifacts are
// indexed again, so that the deleted versions disappear.
type Cleanup struct {
	store     CleanupStore
	versions  VersionStore
	manifests ManifestSource
	artifacts ArtifactIndex
	source    ConfigurationSource
	publisher eventbus.Publisher
	logger    *slog.Logger
	now       func() time.Time
}

var _ task.Executor = (*Cleanup)(nil)

// NewCleanup creates the executor of RegistryCleanup tasks, which cleans up
// the versions in versions by the policies in store and then refreshes
// artifacts, which may be nil. Versions in use are found in the
// configuration of source. The start and completion of every cleanup are
// published to publisher, which may be nil.
func NewCleanup(
	store CleanupStore,
	versions VersionStore,
	manifests ManifestSource,
	artifacts ArtifactIndex,
	source ConfigurationSource,
	publisher eventbus.Publisher,
	logger *slog.Logger,
) *Cleanup {
	return &Cleanup{
		store:     store,
		versions:  versions,
		manifests: manifests,
		artifacts: artifacts,
		source:    source,
		publisher: publisher,
		logger:    logger,
		now:       time.Now,
	}
}

// cleanupPlan is what a cleanup deletes, which the plan of its task records,
// so that a resumed cleanup deletes what it planned before.
type cleanupPlan struct {
	Owner     string    `json:"owner"`
	StartedAt time.Time `json:"startedAt"`
	// Runs are the runs of the applied policies by their name. Dry runs list
	// the versions they would delete.
	Runs map[string]*CleanupRun `json:"runs"`
	// Artifacts are the artifacts whose versions are deleted.
	Artifacts []artifactPlan `json:"artifacts"`
}

// artifactPlan is what a cleanup deletes of an artifact.
type artifactPlan struct {
	Policy    string            `json:"policy"`
	Name      string            `json:"name"`
	Deletions []plannedDeletion `json:"deletions"`
}

// plannedDeletion is a tagged version to delete, together with the untagged
// versions that only it references.
type plannedDeletion struct {
	Version    Version   `json:"version"`
	Dependents []Version `json:"dependents,omitempty"`
}

// artifactResult is what a cleanup deleted of an artifact.
type artifactResult struct {
	Deleted []Version      `json:"deleted"`
	Errors  []CleanupError `json:"errors,omitempty"`
}

// none is the output of steps without one.
type none struct{}

// Plan implements task.Executor. It plans which versions the policies that
// the targets of spec name delete, or all policies without targets. Targets
// that name no policy are invalid, so the task fails without being retried.
func (c *Cleanup) Plan(ctx context.Context, spec task.TaskSpec) (task.Plan, error) {
	only := make([]string, 0, len(spec.Targets))
	for _, target := range spec.Targets {
		only = append(only, target.Service)
	}

	planned, err := c.plan(ctx, only)
	if err != nil {
		return task.Plan{}, err
	}

	raw, err := json.Marshal(planned)
	if err != nil {
		return task.Plan{}, fmt.Errorf("failed to encode plan: %w", err)
	}

	return task.Plan{Steps: planSteps(planned), Data: raw}, nil
}

// planSteps returns the steps that Execute reports for planned, in the order
// it starts them: the deletion of the versions of every artifact, the
// recording of the runs and the refresh of the artifacts.
func planSteps(planned cleanupPlan) []task.TaskStep {
	steps := make([]task.TaskStep, 0, len(planned.Artifacts)+2) //nolint:mnd // The runs and the refresh.

	for _, artifact := range planned.Artifacts {
		steps = append(steps, task.TaskStep{
			Name:   stepDeleteVersions,
			Target: artifact.Name,
			Phase:  task.TaskStepPhasePending,
		})
	}

	return append(steps,
		task.TaskStep{Name: stepRecordRuns, Target: CleanupApplication, Phase: task.TaskStepPhasePending},
		task.TaskStep{Name: stepRefreshArtifacts, Target: CleanupApplication, Phase: task.TaskStepPhasePending},
	)
}

// Execute implements task.Executor. It records the runs of the policies as
// started, deletes the versions of every artifact in a step of its own,
// records the runs as finished and then indexes the artifacts again before
// it announces the cleanup, reporting the steps of planSteps to progress as
// it starts them. Every step is idempotent: a step that runs
// again counts versions that are already gone as deleted.
func (c *Cleanup) Execute(
	ctx workflow.Context, _ task.TaskSpec, raw json.RawMessage, progress task.Progress,
) error {
	planned, err := workflow.Decode[cleanupPlan](raw)
	if err != nil {
		return err
	}

	for _, run := range planned.Runs {
		run.Task = ctx.ID()
	}

	_, err = workflow.Step(ctx, "start", func(ctx context.Context) (none, error) {
		return none{}, c.start(ctx, planned.StartedAt, planned.Runs)
	})
	if err != nil {
		return fmt.Errorf("failed to start cleanup: %w", err)
	}

	err = c.deleteArtifacts(ctx, planned, progress)
	if err != nil {
		return err
	}

	err = progress.Start(ctx, len(planned.Artifacts))
	if err != nil {
		return fmt.Errorf("failed to record progress of the runs: %w", err)
	}

	summary, err := workflow.Step(ctx, "finish", func(ctx context.Context) (CleanupSummary, error) {
		return c.finish(ctx, planned.StartedAt, planned.Runs)
	})
	if err != nil {
		return fmt.Errorf("failed to finish cleanup: %w", err)
	}

	err = progress.Start(ctx, len(planned.Artifacts)+1)
	if err != nil {
		return fmt.Errorf("failed to record progress of the refresh: %w", err)
	}

	_, err = workflow.Step(ctx, "refresh", func(ctx context.Context) (none, error) {
		return none{}, c.refresh(ctx, summary, len(planned.Runs) > 0)
	})
	if err != nil {
		return fmt.Errorf("failed to refresh artifacts: %w", err)
	}

	return nil
}

// deleteArtifacts deletes the versions of every artifact of planned in a
// step of its own and adds what it deleted to the runs of their policies.
func (c *Cleanup) deleteArtifacts(ctx workflow.Context, planned cleanupPlan, progress task.Progress) error {
	if len(planned.Artifacts) == 0 {
		return nil
	}

	// The versions of all artifacts are deleted at once, by a run of the
	// workflow per artifact, which the cleanup then awaits one by one.
	cleanup := ctx.ID()

	_, err := workflow.Step(ctx, "dispatch", func(ctx context.Context) (none, error) {
		for _, artifact := range planned.Artifacts {
			err := c.versions.DeleteVersions(ctx, cleanup, artifact.Name, deletionOrder(artifact))
			if err != nil {
				return none{}, err //nolint:wrapcheck // The repository adds the context.
			}
		}

		return none{}, nil
	})
	if err != nil {
		return fmt.Errorf("failed to start deleting versions: %w", err)
	}

	for index, artifact := range planned.Artifacts {
		err := progress.Start(ctx, index)
		if err != nil {
			return fmt.Errorf("failed to record progress of %s: %w", artifact.Name, err)
		}

		result, err := workflow.Step(ctx, "delete/"+artifact.Name, func(ctx context.Context) (artifactResult, error) {
			return c.deleteArtifact(ctx, cleanup, planned.Owner, artifact)
		})
		if err != nil {
			return fmt.Errorf("failed to clean up %s: %w", artifact.Name, err)
		}

		run := planned.Runs[artifact.Policy]
		for _, version := range result.Deleted {
			record(run, artifact.Name, version)
		}

		run.Errors = append(run.Errors, result.Errors...)
	}

	return nil
}

// deletionOrder returns the IDs of the versions of an artifact in the order
// they are deleted: every tagged version followed by the untagged versions
// that only it references, so that the workflow, which stops at the first
// version that it cannot delete, never deletes a version that a kept one
// references.
func deletionOrder(artifact artifactPlan) []int64 {
	var ids []int64

	for _, planned := range artifact.Deletions {
		ids = append(ids, planned.Version.ID)

		for _, dependent := range planned.Dependents {
			ids = append(ids, dependent.ID)
		}
	}

	return ids
}

// refresh indexes the artifacts again and then announces the completed
// cleanup if any policy ran, so that the replicas render the artifacts and
// policies again.
func (c *Cleanup) refresh(ctx context.Context, summary CleanupSummary, ran bool) error {
	refreshedAt := c.now()

	if c.artifacts != nil {
		_, err := c.artifacts.Refresh(ctx, refreshedAt)
		if err != nil {
			return err //nolint:wrapcheck // The index adds the context.
		}
	}

	if ran {
		c.announce(ctx, EventCleanupCompleted, summary, refreshedAt)
	}

	return nil
}

// newRuns starts the runs of the policies, or only of the policies named
// only if it is set. Policies that cannot be applied report why.
func newRuns(
	policies []CleanupPolicy,
	only []string,
	startedAt time.Time,
	invalid map[string]error,
) map[string]*CleanupRun {
	runs := make(map[string]*CleanupRun, len(policies))

	for _, policy := range policies {
		name := policy.Metadata.Name
		if len(only) > 0 && !slices.Contains(only, name) {
			continue
		}

		runs[name] = &CleanupRun{StartedAt: startedAt, DryRun: policy.Spec.DryRun, Versions: []CleanedVersion{}}

		err, isInvalid := invalid[name]
		if isInvalid {
			runs[name].Errors = append(runs[name].Errors, CleanupError{Message: err.Error()})
		}
	}

	return runs
}

// plan plans which versions the policies delete, or only the policies named
// only if it is set. Every artifact is cleaned up by the first policy that
// matches it, so the artifacts of a single policy are those it would clean up
// together with all other policies. Nothing is deleted if the versions in
// use cannot be determined, which the runs report instead.
func (c *Cleanup) plan(ctx context.Context, only []string) (cleanupPlan, error) {
	policies, err := c.store.ListPolicies(ctx)
	if err != nil {
		return cleanupPlan{}, err //nolint:wrapcheck // The store adds the context.
	}

	rules, invalid := compileRules(policies)
	planned := cleanupPlan{StartedAt: c.now(), Runs: newRuns(policies, only, c.now(), invalid)}

	for _, name := range only {
		if _, ok := planned.Runs[name]; !ok {
			return cleanupPlan{}, fmt.Errorf("%w: cleanup policy %s not found", task.ErrInvalid, name)
		}
	}

	if len(planned.Runs) == 0 || len(rules) == 0 {
		return planned, nil
	}

	err = c.planArtifacts(ctx, rules, &planned)
	if err != nil {
		if ctx.Err() != nil {
			return cleanupPlan{}, ctx.Err() //nolint:wrapcheck // The step is retried.
		}

		// The policies show why they were not applied.
		planned.Artifacts = nil

		for _, run := range planned.Runs {
			run.Errors = append(run.Errors, CleanupError{Message: err.Error()})
		}
	}

	return planned, nil
}

// planArtifacts plans the cleanup of every artifact whose policy runs.
func (c *Cleanup) planArtifacts(ctx context.Context, rules rules, planned *cleanupPlan) error {
	snapshot, err := c.source.Snapshot(ctx)
	if err != nil {
		return fmt.Errorf("failed to get configuration: %w", err)
	}

	owner, _, err := gitHubRepository(snapshot.Revision.Repository)
	if err != nil {
		return err
	}

	inUse, err := deployedReferences(snapshot.FS, owner)
	if err != nil {
		return err
	}

	state, err := c.versions.Load(ctx)
	if err != nil {
		return fmt.Errorf("failed to load artifacts: %w", err)
	}

	planned.Owner = state.Owner

	for _, pkg := range state.Packages {
		err := c.planPackage(ctx, pkg.Name, rules, inUse, planned)
		if err != nil {
			return err
		}
	}

	return nil
}

// planPackage plans the cleanup of an artifact if its policy runs. Failures
// of the artifact are reported in the run of its policy.
func (c *Cleanup) planPackage(
	ctx context.Context,
	name string,
	rules rules,
	inUse *deployed,
	planned *cleanupPlan,
) error {
	matched, matches := rules.match(name)
	run, running := planned.Runs[matched.name]

	if !matches || !running {
		return nil
	}

	run.Artifacts++

	artifact, err := c.planArtifact(ctx, planned.Owner, name, matched, inUse, run)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err() //nolint:wrapcheck // Cancellation is not a failure of the artifact.
		}

		run.Errors = append(run.Errors, CleanupError{Artifact: name, Message: err.Error()})

		return nil
	}

	if artifact != nil {
		planned.Artifacts = append(planned.Artifacts, *artifact)
	}

	return nil
}

// planArtifact plans which versions of an artifact a policy deletes, together
// with the untagged versions that only they reference. Dry runs record the
// versions they would delete right away and delete nothing.
func (c *Cleanup) planArtifact(
	ctx context.Context,
	owner, name string,
	policy rule,
	refs *deployed,
	run *CleanupRun,
) (*artifactPlan, error) {
	state, err := c.versions.Versions(ctx, name)
	if err != nil {
		return nil, err //nolint:wrapcheck // The repository adds the context.
	}

	deletions := plan(policy.spec, state.Versions, refs.inUse(name), c.now())
	if len(deletions) == 0 {
		return nil, nil //nolint:nilnil // Nothing to delete.
	}

	if policy.spec.DryRun {
		for _, version := range deletions {
			record(run, name, version)
		}

		return nil, nil //nolint:nilnil // Nothing to delete.
	}

	dependents := c.dependents(ctx, strings.ToLower(owner)+"/"+name, state.Versions, deletions)
	artifact := &artifactPlan{Policy: policy.name, Name: name}

	for _, version := range deletions {
		artifact.Deletions = append(artifact.Deletions, plannedDeletion{
			Version:    version,
			Dependents: dependents[version.Name],
		})
	}

	return artifact, nil
}

// deleteArtifact awaits the run of the cleanup called cleanup that deletes
// the planned versions of an artifact and checks which of them it deleted.
// Versions that were not deleted are reported once per cause.
func (c *Cleanup) deleteArtifact(
	ctx context.Context,
	cleanup, owner string,
	artifact artifactPlan,
) (artifactResult, error) {
	result := artifactResult{Deleted: []Version{}}

	run, err := c.versions.AwaitDeletion(ctx, cleanup, artifact.Name)
	if err != nil {
		if ctx.Err() != nil {
			return artifactResult{}, ctx.Err() //nolint:wrapcheck // The step is retried.
		}

		result.Errors = []CleanupError{{Artifact: artifact.Name, Message: err.Error(), Versions: len(artifact.Deletions)}}

		return result, nil
	}

	var failures deleteFailures

	for _, deletion := range artifact.Deletions {
		err := c.deleted(ctx, owner, artifact.Name, deletion.Version, run)
		if err != nil {
			failures.add(err)

			continue
		}

		result.Deleted = append(result.Deleted, deletion.Version)

		for _, dependent := range deletion.Dependents {
			failures.add(c.deleted(ctx, owner, artifact.Name, dependent, run))
		}
	}

	// An interrupted step runs again once the cleanup resumes.
	if ctx.Err() != nil {
		return artifactResult{}, ctx.Err() //nolint:wrapcheck // The step is retried.
	}

	result.Errors = failures.errors(artifact.Name)

	return result, nil
}

// finish records the runs of the policies and announces the cleanup.
func (c *Cleanup) finish(
	ctx context.Context,
	startedAt time.Time,
	runs map[string]*CleanupRun,
) (CleanupSummary, error) {
	finishedAt := c.now()
	summary := CleanupSummary{StartedAt: startedAt}

	for _, run := range runs {
		run.FinishedAt = &finishedAt

		if !run.DryRun {
			summary.Deleted += run.Deleted
		}
	}

	err := c.saveRuns(ctx, runs)
	if err != nil {
		return CleanupSummary{}, err
	}

	return summary, nil
}

// start records the runs of the policies as in progress and announces the
// cleanup, unless no policy runs.
func (c *Cleanup) start(ctx context.Context, startedAt time.Time, runs map[string]*CleanupRun) error {
	err := c.saveRuns(ctx, runs)
	if err != nil {
		return err
	}

	if len(runs) > 0 {
		c.announce(ctx, EventCleanupStarted, CleanupSummary{StartedAt: startedAt}, startedAt)
	}

	return nil
}

// saveRuns records the runs of the policies.
func (c *Cleanup) saveRuns(ctx context.Context, runs map[string]*CleanupRun) error {
	records := make(map[string]CleanupRun, len(runs))
	for name, run := range runs {
		records[name] = *run
	}

	return c.store.RecordRuns(ctx, records) //nolint:wrapcheck // The store adds the context.
}

// announce publishes an event of eventType of a cleanup, if there is a
// publisher. Failed announcements are only logged.
func (c *Cleanup) announce(ctx context.Context, eventType string, summary CleanupSummary, occurredAt time.Time) {
	if c.publisher == nil {
		return
	}

	evt, err := newCleanupEvent(eventType, summary, occurredAt)
	if err == nil {
		err = c.publisher.Publish(ctx, evt)
	}

	if err != nil {
		c.logger.WarnContext(ctx, "Failed to announce cleanup", slog.Any("error", err))
	}
}

// deleteFailures counts the versions that could not be deleted by their
// cause, such as missing permissions, so that one cause is reported once
// instead of once per version.
type deleteFailures struct {
	causes []string
	counts map[string]int
}

func (f *deleteFailures) add(err error) {
	if err == nil {
		return
	}

	// The cause leaves out which version failed.
	cause := err

	unwrapped := errors.Unwrap(err)
	if unwrapped != nil {
		cause = unwrapped
	}

	if f.counts == nil {
		f.counts = make(map[string]int)
	}

	key := cause.Error()
	if f.counts[key] == 0 {
		f.causes = append(f.causes, key)
	}

	f.counts[key]++
}

// errors returns one error of an artifact per cause.
func (f *deleteFailures) errors(artifact string) []CleanupError {
	failures := make([]CleanupError, 0, len(f.causes))
	for _, cause := range f.causes {
		failures = append(failures, CleanupError{Artifact: artifact, Message: cause, Versions: f.counts[cause]})
	}

	return failures
}

// UnmarshalJSON decodes an error. Runs that were recorded before errors had
// fields stored them as text, which becomes the message.
func (e *CleanupError) UnmarshalJSON(data []byte) error {
	var message string

	err := json.Unmarshal(data, &message)
	if err == nil {
		*e = CleanupError{Message: message}

		return nil
	}

	// A type without the method, so that the fields are decoded as usual.
	type fields CleanupError

	err = json.Unmarshal(data, (*fields)(e))
	if err != nil {
		return fmt.Errorf("failed to decode cleanup error: %w", err)
	}

	return nil
}

// deleted checks that the workflow run at run deleted a version, which fails
// with ErrDeleteRefused if the version still exists.
func (c *Cleanup) deleted(ctx context.Context, owner, name string, version Version, run string) error {
	exists, err := c.versions.VersionExists(ctx, owner, name, version.ID)
	if err != nil {
		return err //nolint:wrapcheck // The repository adds the context.
	}

	// The cause leaves out the version, so that it is reported once.
	if exists {
		return fmt.Errorf("version %d of %s: %w", version.ID, name, fmt.Errorf("%w, see %s", ErrDeleteRefused, run))
	}

	c.logger.InfoContext(ctx, "Deleted artifact version",
		slog.String("artifact", name),
		slog.String("digest", version.Name),
		slog.Any("tags", version.Metadata.Container.Tags),
	)

	return nil
}

// record adds a deleted version to a run.
func record(run *CleanupRun, name string, version Version) {
	run.Deleted++

	if len(run.Versions) < maxCleanedVersions {
		run.Versions = append(run.Versions, cleanedVersion(name, version))
	}
}

// dependents returns the untagged versions to delete with each deleted
// version by its digest: its referrers, such as signatures tagged
// sha256-<hash>.sig, and the manifests it references, such as the platforms
// of a multi-platform image. Manifests that a kept version references are
// kept. If the manifests of a kept version cannot be looked up, such as for a
// private package, no manifests are deleted, as they may be shared.
func (c *Cleanup) dependents(
	ctx context.Context,
	repository string,
	versions []Version,
	deletions []Version,
) map[string][]Version {
	deleted := make(map[string]bool, len(deletions))
	for _, version := range deletions {
		deleted[version.Name] = true
	}

	dependents, untagged := referrers(versions, deleted)

	protected, ok := c.childrenOf(ctx, repository, kept(versions, deleted))
	if !ok {
		return dependents
	}

	scheduled := make(map[string]bool)

	for _, version := range deletions {
		digests, err := c.manifests.Children(ctx, repository, version.Name)
		if err != nil {
			continue
		}

		for _, digest := range digests {
			child, found := untagged[digest]
			if !found || protected[digest] || scheduled[digest] {
				continue
			}

			scheduled[digest] = true

			dependents[version.Name] = append(dependents[version.Name], child)
		}
	}

	return dependents
}

// kept returns the digests of the tagged versions that are not deleted.
func kept(versions []Version, deleted map[string]bool) []string {
	var digests []string

	for _, version := range taggedVersions(versions) {
		if !deleted[version.Name] {
			digests = append(digests, version.Name)
		}
	}

	return digests
}

// referrers returns the referrers of the deleted versions by the digest of
// the version they refer to, and the untagged versions by their digest.
func referrers(versions []Version, deleted map[string]bool) (map[string][]Version, map[string]Version) {
	dependents := make(map[string][]Version)
	untagged := make(map[string]Version)

	for _, version := range versions {
		subject, isReferrer := referrerSubject(version)

		switch {
		case isReferrer && deleted[subject]:
			dependents[subject] = append(dependents[subject], version)
		case len(version.Metadata.Container.Tags) == 0:
			untagged[version.Name] = version
		}
	}

	return dependents, untagged
}

// childrenOf returns the manifests that any of the given artifacts reference
// and whether all of them could be looked up.
func (c *Cleanup) childrenOf(ctx context.Context, repository string, digests []string) (map[string]bool, bool) {
	var (
		lock     sync.Mutex
		children = make(map[string]bool)
	)

	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(lookups)

	for _, digest := range digests {
		group.Go(func() error {
			references, err := c.manifests.Children(groupCtx, repository, digest)
			if err != nil {
				return err //nolint:wrapcheck // Only whether all lookups succeeded matters.
			}

			lock.Lock()
			defer lock.Unlock()

			for _, reference := range references {
				children[reference] = true
			}

			return nil
		})
	}

	return children, group.Wait() == nil
}

// referrerSubject returns the digest of the version that a referrer, such as
// a signature tagged sha256-<hash>.sig, refers to, and whether the version is
// a referrer: all of its tags are referrer tags of the same subject.
func referrerSubject(version Version) (string, bool) {
	tags := version.Metadata.Container.Tags
	if len(tags) == 0 {
		return "", false
	}

	var subject string

	for _, tag := range tags {
		if !referrerTag.MatchString(tag) {
			return "", false
		}

		hash, _, _ := strings.Cut(strings.TrimPrefix(tag, "sha256-"), ".")

		if subject != "" && subject != "sha256:"+hash {
			return "", false
		}

		subject = "sha256:" + hash
	}

	return subject, true
}
