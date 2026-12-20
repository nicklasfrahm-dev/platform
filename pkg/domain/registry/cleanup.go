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

	"github.com/cloudevents/sdk-go/v2/event"
	"golang.org/x/sync/errgroup"

	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
)

const (
	// DefaultCleanupInterval is how often the cleanup policies are applied.
	DefaultCleanupInterval = time.Hour
	// DefaultCleanupCheck is how often replicas check whether the cleanup is
	// due, so that it runs about once per interval even if replicas restart.
	DefaultCleanupCheck = 5 * time.Minute
)

// ErrCleanupBusy is returned if a policy cannot be applied right now, as
// another replica is cleaning up.
var ErrCleanupBusy = errors.New("another cleanup is running")

// VersionStore reads and deletes the versions of the packages linked to the
// configuration repository.
type VersionStore interface {
	Load(ctx context.Context) (*State, error)
	Versions(ctx context.Context, name string) (*VersionState, error)
	DeleteVersion(ctx context.Context, owner, name string, id int64) error
}

// ManifestSource looks up the manifests that an artifact references.
type ManifestSource interface {
	Children(ctx context.Context, repository, digest string) ([]string, error)
}

// Cleanup applies the cleanup policies to the artifacts.
type Cleanup struct {
	store     CleanupStore
	versions  VersionStore
	manifests ManifestSource
	source    ConfigurationSource
	publisher eventbus.Publisher
	logger    *slog.Logger
	now       func() time.Time
}

// NewCleanup creates a cleanup of the versions in versions by the policies in
// store. Versions in use are found in the configuration of source. The
// completion of every cleanup is published to publisher, which may be nil.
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

// Run applies the policies once per interval until ctx is cancelled. Every
// replica checks whether the cleanup is due every check, and only one of them
// applies the policies at a time.
func (c *Cleanup) Run(ctx context.Context, interval, check time.Duration) {
	ticker := time.NewTicker(check)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		ran, err := c.store.Exclusive(ctx, interval, c.Apply)
		if err != nil && ctx.Err() == nil {
			c.logger.ErrorContext(ctx, "Failed to clean up registry", slog.Any("error", err))
		} else if ran {
			c.logger.InfoContext(ctx, "Cleaned up registry")
		}
	}
}

// Apply applies the policies to all artifacts. Every artifact is cleaned up by
// the first policy that matches it. Nothing is deleted if the versions in use
// cannot be determined.
func (c *Cleanup) Apply(ctx context.Context) error {
	return c.apply(ctx, "")
}

// ApplyPolicy applies a single policy to the artifacts that it cleans up,
// unless another replica is cleaning up, which it reports as
// ErrCleanupBusy. The hourly cleanup is not delayed.
func (c *Cleanup) ApplyPolicy(ctx context.Context, name string) error {
	ran, err := c.store.Locked(ctx, func(ctx context.Context) error {
		return c.apply(ctx, name)
	})
	if err != nil {
		return err //nolint:wrapcheck // The cleanup adds the context.
	}

	if !ran {
		return ErrCleanupBusy
	}

	return nil
}

// HandleRequested applies the policy that an event of a requested run names.
// Errors retry the event, such as while another replica is cleaning up.
func (c *Cleanup) HandleRequested(ctx context.Context, evt event.Event) error {
	var request PolicyEventData

	err := evt.DataAs(&request)
	if err != nil {
		return fmt.Errorf("failed to decode requested cleanup: %w", err)
	}

	err = c.ApplyPolicy(ctx, request.Name)
	if errors.Is(err, ErrPolicyNotFound) {
		// The policy was deleted meanwhile, so there is nothing to retry.
		return nil
	}

	return err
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

// apply applies the policies to all artifacts, or only the policy named only
// if it is set. Every artifact is cleaned up by the first policy that
// matches it, so the artifacts of a single policy are those it would clean
// up together with all other policies.
func (c *Cleanup) apply(ctx context.Context, only string) error {
	startedAt := c.now()

	policies, err := c.store.ListPolicies(ctx)
	if err != nil || len(policies) == 0 {
		return err //nolint:wrapcheck // The store adds the context.
	}

	rules, invalid := compileRules(policies)

	runs := newRuns(policies, only, startedAt, invalid)
	if len(runs) == 0 {
		return fmt.Errorf("%w: %s", ErrPolicyNotFound, only)
	}

	err = c.applyRules(ctx, rules, runs)
	if err != nil {
		// The policies show why they were not applied.
		for _, run := range runs {
			run.Errors = append(run.Errors, CleanupError{Message: err.Error()})
		}
	}

	return errors.Join(err, c.finish(ctx, startedAt, runs))
}

// applyRules cleans up every artifact that a rule matches.
func (c *Cleanup) applyRules(ctx context.Context, rules rules, runs map[string]*CleanupRun) error {
	if len(rules) == 0 {
		return nil
	}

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

	return c.cleanArtifacts(ctx, state, rules, inUse, runs)
}

// cleanArtifacts cleans up every artifact whose policy is running.
func (c *Cleanup) cleanArtifacts(
	ctx context.Context,
	state *State,
	rules rules,
	inUse *deployed,
	runs map[string]*CleanupRun,
) error {
	for _, pkg := range state.Packages {
		matched, matches := rules.match(pkg.Name)
		run, running := runs[matched.name]

		if !matches || !running {
			continue
		}

		run.Artifacts++

		err := c.clean(ctx, state.Owner, pkg.Name, matched.spec, inUse, run)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err() //nolint:wrapcheck // Cancellation is not a failure of the artifact.
			}

			run.Errors = append(run.Errors, CleanupError{Artifact: pkg.Name, Message: err.Error()})
		}
	}

	return nil
}

// finish records the runs of the policies and announces the cleanup.
func (c *Cleanup) finish(ctx context.Context, startedAt time.Time, runs map[string]*CleanupRun) error {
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

	ctx = context.WithoutCancel(ctx)

	err := c.store.RecordRuns(ctx, records)
	if err != nil {
		return err //nolint:wrapcheck // The store adds the context.
	}

	if c.publisher == nil {
		return nil
	}

	evt, err := newCleanupEvent(summary, finishedAt)
	if err == nil {
		err = c.publisher.Publish(ctx, evt)
	}

	if err != nil {
		c.logger.WarnContext(ctx, "Failed to announce cleanup", slog.Any("error", err))
	}

	return nil
}

// clean deletes the versions of an artifact that a policy plans, together
// with the untagged versions that only they reference, and records them.
func (c *Cleanup) clean(
	ctx context.Context,
	owner, name string,
	spec CleanupPolicySpec,
	refs *deployed,
	run *CleanupRun,
) error {
	state, err := c.versions.Versions(ctx, name)
	if err != nil {
		return err //nolint:wrapcheck // The repository adds the context.
	}

	deletions := plan(spec, state.Versions, refs.inUse(name), c.now())
	if len(deletions) == 0 {
		return nil
	}

	if spec.DryRun {
		for _, version := range deletions {
			record(run, name, version)
		}

		return nil
	}

	dependents := c.dependents(ctx, strings.ToLower(owner)+"/"+name, state.Versions, deletions)

	var failures deleteFailures

	for _, version := range deletions {
		// The tagged version goes first, so that no version references a
		// deleted one.
		err := c.delete(ctx, owner, name, version)
		if err != nil {
			failures.add(err)

			continue
		}

		record(run, name, version)

		for _, dependent := range dependents[version.Name] {
			failures.add(c.delete(ctx, owner, name, dependent))
		}
	}

	if ctx.Err() != nil {
		return ctx.Err() //nolint:wrapcheck // Cancellation is not a failure of the versions.
	}

	run.Errors = append(run.Errors, failures.errors(name)...)

	return nil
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
