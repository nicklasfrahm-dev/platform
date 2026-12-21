package registry_test

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
)

// envTestDatabaseURL selects the database the PostgreSQL tests run against.
// Its cleanup tables are cleared before the tests.
const envTestDatabaseURL = "UP_TEST_DATABASE_URL"

// openTestStore opens the test database twice, which also checks that the
// migrations can be applied again, and clears the cleanup tables.
func openTestStore(t *testing.T) *registry.Postgres {
	t.Helper()

	url := os.Getenv(envTestDatabaseURL)
	if url == "" {
		t.Skipf("%s is not set", envTestDatabaseURL)
	}

	ctx := t.Context()

	first, err := registry.OpenPostgres(ctx, url)
	if err != nil {
		t.Fatal(err)
	}

	first.Close()

	store, err := registry.OpenPostgres(ctx, url)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(store.Close)

	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}

	_, err = conn.Exec(ctx, "TRUNCATE cleanup_policies, cleanup_runs")
	if err != nil {
		t.Fatal(err)
	}

	err = conn.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}

	return store
}

// postgresSpec is the spec of the images policy in the PostgreSQL tests.
func postgresSpec() registry.CleanupPolicySpec {
	return registry.CleanupPolicySpec{
		DisplayName:   "Images older than two weeks",
		Pattern:       imagesPattern,
		OlderThan:     2,
		OlderThanUnit: registry.AgeUnitMonths,
		KeepLatest:    5,
		DryRun:        true,
	}
}

// storePolicies stores the images policy, which ran, and a policy for all
// artifacts, which did not.
func storePolicies(t *testing.T, store *registry.Postgres) {
	t.Helper()

	ctx := t.Context()

	_, err := store.SetPolicy(ctx, imagesPolicy, postgresSpec())
	if err != nil {
		t.Fatal(err)
	}

	_, err = store.SetPolicy(ctx, "all", registry.CleanupPolicySpec{Pattern: ".*", KeepLatest: 50, Priority: 10})
	if err != nil {
		t.Fatal(err)
	}

	finished := now()
	run := registry.CleanupRun{StartedAt: now(), FinishedAt: &finished, Artifacts: 2, Deleted: 3}

	err = store.RecordRuns(ctx, map[string]registry.CleanupRun{imagesPolicy: run, "deleted": run})
	if err != nil {
		t.Fatal(err)
	}
}

//nolint:paralleltest // The tests share the database.
func TestPostgresPolicies(t *testing.T) {
	store := openTestStore(t)
	ctx := t.Context()

	storePolicies(t, store)

	policies, err := store.ListPolicies(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if len(policies) != 2 || policies[0].Metadata.Name != imagesPolicy || policies[0].Spec != postgresSpec() {
		t.Fatalf("got policies %+v", policies)
	}

	if last := policies[0].Status.LastRun; last == nil || last.Deleted != 3 || !last.StartedAt.Equal(now()) {
		t.Fatalf("got last run %+v", last)
	}

	// Policies without a unit are stored in days.
	if policies[1].Spec.OlderThanUnit != registry.AgeUnitDays {
		t.Fatalf("got unit %q of a policy without unit", policies[1].Spec.OlderThanUnit)
	}

	if policies[1].Status.LastRun != nil {
		t.Fatalf("got last run %+v of a policy that did not run", policies[1].Status.LastRun)
	}
}

//nolint:paralleltest // The tests share the database.
func TestPostgresDeletePolicy(t *testing.T) {
	store := openTestStore(t)
	ctx := t.Context()

	storePolicies(t, store)

	err := store.DeletePolicy(ctx, imagesPolicy)
	if err != nil {
		t.Fatal(err)
	}

	_, err = store.GetPolicy(ctx, imagesPolicy)
	if !errors.Is(err, registry.ErrPolicyNotFound) {
		t.Fatalf("got %v after deleting the policy", err)
	}

	err = store.DeletePolicy(ctx, imagesPolicy)
	if !errors.Is(err, registry.ErrPolicyNotFound) {
		t.Fatalf("got %v deleting a missing policy", err)
	}
}

// recordRun records a run of the images policy that deleted versions, first
// in progress and then finished, which replaces it.
func recordRun(t *testing.T, store *registry.Postgres, started time.Time, deleted int) {
	t.Helper()

	err := store.RecordRuns(t.Context(), map[string]registry.CleanupRun{
		imagesPolicy: {StartedAt: started, Deleted: deleted},
	})
	if err != nil {
		t.Fatal(err)
	}

	err = store.RecordRuns(t.Context(), map[string]registry.CleanupRun{
		imagesPolicy: {StartedAt: started, FinishedAt: &started, Deleted: deleted},
	})
	if err != nil {
		t.Fatal(err)
	}
}

// checkAllRuns checks that the runs of all policies are the runs of the images
// policy of TestPostgresRuns, which name their policy.
func checkAllRuns(t *testing.T, store *registry.Postgres) {
	t.Helper()

	all, err := store.ListAllRuns(t.Context())
	if err != nil || len(all) != registry.MaxCleanupRuns || all[0].Policy != imagesPolicy || all[0].Deleted != 6 {
		t.Fatalf("got runs %+v and %v of all policies", all, err)
	}
}

//nolint:paralleltest // The tests share the database.
func TestPostgresRuns(t *testing.T) {
	store := openTestStore(t)
	ctx := t.Context()

	storePolicies(t, store)

	// The run of storePolicies and six more, one hour apart.
	for hour := 1; hour <= 6; hour++ {
		recordRun(t, store, now().Add(time.Duration(hour)*time.Hour), hour)
	}

	runs, err := store.ListRuns(ctx, imagesPolicy)
	if err != nil {
		t.Fatal(err)
	}

	if len(runs) != registry.MaxCleanupRuns || runs[0].Deleted != 6 || runs[0].FinishedAt == nil ||
		runs[len(runs)-1].Deleted != 2 {
		t.Fatalf("got runs %+v, want the 5 newest, newest first", runs)
	}

	checkAllRuns(t, store)

	err = store.DeletePolicy(ctx, imagesPolicy)
	if err != nil {
		t.Fatal(err)
	}

	runs, err = store.ListRuns(ctx, imagesPolicy)
	if err != nil || len(runs) != 0 {
		t.Fatalf("got runs %+v and %v of a deleted policy", runs, err)
	}
}
