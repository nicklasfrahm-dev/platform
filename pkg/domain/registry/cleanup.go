package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

const (
	// DefaultCleanupInterval is how often the cleanup policies are applied.
	DefaultCleanupInterval = time.Hour
	// DefaultCleanupCheck is how often replicas start the cleanup of the
	// current interval, which only the first one does, so that it runs once
	// per interval even if replicas restart.
	DefaultCleanupCheck = 5 * time.Minute

	// cleanupWorkflow is the name of the workflow that applies the policies.
	// Small changes to its steps are patches, see workflow.Context.Patched,
	// larger ones a new version, see workflow.Versions.
	cleanupWorkflow = "cleanup"
	// cleanupQueue runs the cleanups one at a time across all replicas, as
	// they share the partition cleanupPartition.
	cleanupQueue     = "cleanup"
	cleanupPartition = "registry"
)

// ErrCleanupNotRegistered is returned if a cleanup is started before its
// workflow was registered.
var ErrCleanupNotRegistered = errors.New("cleanup workflow is not registered")

// VersionStore reads and deletes the versions of the packages linked to the
// configuration repository.
type VersionStore interface {
	Load(ctx context.Context) (*State, error)
	Versions(ctx context.Context, name string) (*VersionState, error)
	DeleteVersion(ctx context.Context, owner, name string, id int64) error
}

// ManifestSource looks up the manifests that an artifact references.
type ManifestSource interface {
	Children(ctx context.Context, repository string, digest string) ([]string, error)
}

// Cleanup applies the cleanup policies to the artifacts in a durable
// workflow, so that a cleanup that is interrupted, such as by a restart,
// resumes after the last artifact it cleaned up instead of failing.
type Cleanup struct {
	store     CleanupStore
	versions  VersionStore
	manifests ManifestSource
	source    ConfigurationSource
	publisher eventbus.Publisher
	logger    *slog.Logger
	now       func() time.Time
	workflow  *workflow.Workflow[cleanupInput, CleanupSummary]
}

// NewCleanup creates a cleanup of the versions in versions by the policies in
// store. Versions in use are found in the configuration of source. The
// completion of every cleanup is published to publisher, which may be nil.
// Its workflow must be registered before cleanups start, see Register.
func NewCleanup(
	store CleanupStore,
	versions VersionStore,
	manifests ManifestSource,
	source ConfigurationSource,
	publisher eventbus.Publisher,
	logger *slog.Logger,
) *Cleanup {
	return &Cleanup{
		store:     store,
		versions:  versions,
		manifests: manifests,
		source:    source,
		publisher: publisher,
		logger:    logger,
		now:       time.Now,
	}
}

// Register registers the workflow of the cleanup with engine, which must
// happen before the engine runs any workflow, so that it resumes the
// cleanups in flight.
func (c *Cleanup) Register(engine workflow.Engine) error {
	run, err := workflow.Register(engine, cleanupWorkflow, workflow.Versions[cleanupInput, CleanupSummary]{
		1: c.run,
	})
	if err != nil {
		return fmt.Errorf("failed to register cleanup workflow: %w", err)
	}

	c.workflow = &run

	return nil
}

// Run starts the cleanup of every interval until ctx is cancelled. Every
// replica starts it every check, under an ID derived from the interval, so
// that only the first start of an interval runs.
func (c *Cleanup) Run(ctx context.Context, interval, check time.Duration) {
	ticker := time.NewTicker(check)
	defer ticker.Stop()

	for {
		slot := c.now().UTC().Truncate(interval)

		_, err := c.start(ctx, "cleanup-"+slot.Format(time.RFC3339), cleanupInput{StartedAt: c.now()})
		if err != nil && ctx.Err() == nil {
			c.logger.ErrorContext(ctx, "Failed to start cleanup", slog.Any("error", err))
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Schedule starts a cleanup that applies a single policy, as soon as no
// other cleanup runs.
func (c *Cleanup) Schedule(ctx context.Context, name string) error {
	_, err := c.start(ctx, uuid.NewString(), cleanupInput{Policy: name, StartedAt: c.now()})

	return err
}

// Apply applies the policies, or only the policy named policy if it is set,
// and waits until the cleanup finished.
func (c *Cleanup) Apply(ctx context.Context, policy string) (CleanupSummary, error) {
	run, err := c.start(ctx, uuid.NewString(), cleanupInput{Policy: policy, StartedAt: c.now()})
	if err != nil {
		return CleanupSummary{}, err
	}

	summary, err := run.Result(ctx)
	if err != nil {
		return CleanupSummary{}, fmt.Errorf("failed to clean up: %w", err)
	}

	return summary, nil
}

// start starts a cleanup with an ID. Cleanups run one at a time.
func (c *Cleanup) start(
	ctx context.Context,
	workflowID string,
	input cleanupInput,
) (workflow.Run[CleanupSummary], error) {
	if c.workflow == nil {
		return workflow.Run[CleanupSummary]{}, ErrCleanupNotRegistered
	}

	run, err := c.workflow.Start(ctx, input, workflow.StartOptions{
		ID:           workflowID,
		Queue:        cleanupQueue,
		PartitionKey: cleanupPartition,
	})
	if err != nil {
		return workflow.Run[CleanupSummary]{}, fmt.Errorf("failed to start cleanup: %w", err)
	}

	return run, nil
}

// cleanupInput is the input of the workflow of a cleanup.
type cleanupInput struct {
	// Policy is the only policy to apply, or empty to apply all.
	Policy    string    `json:"policy,omitempty"`
	StartedAt time.Time `json:"startedAt"`
}

// cleanupPlan is what a cleanup deletes, which its first step records, so
// that a resumed cleanup deletes what it planned before.
type cleanupPlan struct {
	Owner string `json:"owner"`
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

// run is the workflow of a cleanup. It plans which versions to delete in its
// first step, deletes the versions of every artifact in a step of its own
// and then records the runs of the policies. A step that runs again counts
// versions that are already gone as deleted.
func (c *Cleanup) run(ctx workflow.Context, input cleanupInput) (CleanupSummary, error) {
	planned, err := workflow.Step(ctx, "plan", func(ctx context.Context) (cleanupPlan, error) {
		return c.plan(ctx, input)
	})
	if err != nil {
		return CleanupSummary{}, fmt.Errorf("failed to plan cleanup: %w", err)
	}

	for _, artifact := range planned.Artifacts {
		result, err := workflow.Step(ctx, "delete/"+artifact.Name, func(ctx context.Context) (artifactResult, error) {
			return c.deleteArtifact(ctx, planned.Owner, artifact)
		})
		if err != nil {
			return CleanupSummary{}, fmt.Errorf("failed to clean up %s: %w", artifact.Name, err)
		}

		run := planned.Runs[artifact.Policy]
		for _, version := range result.Deleted {
			record(run, artifact.Name, version)
		}

		run.Errors = append(run.Errors, result.Errors...)
	}

	summary, err := workflow.Step(ctx, "finish", func(ctx context.Context) (CleanupSummary, error) {
		return c.finish(ctx, input.StartedAt, planned.Runs)
	})
	if err != nil {
		return CleanupSummary{}, fmt.Errorf("failed to finish cleanup: %w", err)
	}

	return summary, nil
}

// newRuns starts the runs of the policies, or only of the policy named only if
// it is set. Policies that cannot be applied report why.
func newRuns(
	policies []CleanupPolicy,
	only string,
	startedAt time.Time,
	invalid map[string]error,
) map[string]*CleanupRun {
	runs := make(map[string]*CleanupRun, len(policies))

	for _, policy := range policies {
		name := policy.Metadata.Name
		if only != "" && name != only {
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

// plan plans which versions the policies delete, or only the policy named
// in the input. Every artifact is cleaned up by the first policy that
// matches it, so the artifacts of a single policy are those it would clean up
// together with all other policies. Nothing is deleted if the versions in
// use cannot be determined, which the runs report instead.
func (c *Cleanup) plan(ctx context.Context, input cleanupInput) (cleanupPlan, error) {
	policies, err := c.store.ListPolicies(ctx)
	if err != nil {
		return cleanupPlan{}, err //nolint:wrapcheck // The store adds the context.
	}

	rules, invalid := compileRules(policies)
	planned := cleanupPlan{Runs: newRuns(policies, input.Policy, input.StartedAt, invalid)}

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

// deleteArtifact deletes the planned versions of an artifact. The tagged
// version goes first, so that no version references a deleted one. Versions
// that fail are reported once per cause.
func (c *Cleanup) deleteArtifact(ctx context.Context, owner string, artifact artifactPlan) (artifactResult, error) {
	result := artifactResult{Deleted: []Version{}}

	var failures deleteFailures

	for _, deletion := range artifact.Deletions {
		err := c.delete(ctx, owner, artifact.Name, deletion.Version)
		if err != nil {
			failures.add(err)

			continue
		}

		result.Deleted = append(result.Deleted, deletion.Version)

		for _, dependent := range deletion.Dependents {
			failures.add(c.delete(ctx, owner, artifact.Name, dependent))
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
	records := make(map[string]CleanupRun, len(runs))

	for name, run := range runs {
		run.FinishedAt = finishedAt
		records[name] = *run

		if !run.DryRun {
			summary.Deleted += run.Deleted
		}
	}

	err := c.store.RecordRuns(ctx, records)
	if err != nil {
		return CleanupSummary{}, err //nolint:wrapcheck // The store adds the context.
	}

	if c.publisher == nil || len(runs) == 0 {
		return summary, nil
	}

	evt, err := newCleanupEvent(summary, finishedAt)
	if err == nil {
		err = c.publisher.Publish(ctx, evt)
	}

	if err != nil {
		c.logger.WarnContext(ctx, "Failed to announce cleanup", slog.Any("error", err))
	}

	return summary, nil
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

// delete deletes a version. Versions that are already gone are fine.
func (c *Cleanup) delete(ctx context.Context, owner, name string, version Version) error {
	err := c.versions.DeleteVersion(ctx, owner, name, version.ID)
	if errors.Is(err, errMissing) {
		return nil
	}

	if err != nil {
		return err //nolint:wrapcheck // The repository adds the context.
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
