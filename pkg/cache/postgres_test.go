package cache_test

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nicklasfrahm-dev/platform/pkg/cache"
)

// envTestDatabaseURL selects the database the PostgreSQL tests run against.
// Its tables are cleared before the tests.
const envTestDatabaseURL = "UP_TEST_DATABASE_URL"

// openTestStore opens the test database twice, which also checks that the
// migrations can be applied again, and clears all tables.
func openTestStore(t *testing.T) *cache.Postgres {
	t.Helper()

	url := os.Getenv(envTestDatabaseURL)
	if url == "" {
		t.Skipf("%s is not set", envTestDatabaseURL)
	}

	ctx := t.Context()

	first, err := cache.OpenPostgres(ctx, url)
	if err != nil {
		t.Fatal(err)
	}

	first.Close()

	store, err := cache.OpenPostgres(ctx, url)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(store.Close)

	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}

	_, err = conn.Exec(ctx, "TRUNCATE cache_state, services, instances, charts, clusters, machines, artifacts")
	if err != nil {
		t.Fatal(err)
	}

	err = conn.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}

	return store
}

// row returns a row whose data is a JSON object holding the name.
func row(t *testing.T, scope, name string) cache.Row {
	t.Helper()

	data, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		t.Fatal(err)
	}

	return cache.Row{Scope: scope, Name: name, Data: data}
}

// names decodes the names of resources stored by row.
func names(t *testing.T, resources ...json.RawMessage) []string {
	t.Helper()

	result := make([]string, 0, len(resources))

	for _, data := range resources {
		var resource struct {
			Name string `json:"name"`
		}

		err := json.Unmarshal(data, &resource)
		if err != nil {
			t.Fatal(err)
		}

		result = append(result, resource.Name)
	}

	return result
}

func replace(
	t *testing.T, store cache.Store, table cache.Table, revision cache.Revision, rows ...cache.Row,
) cache.State {
	t.Helper()

	state, err := store.Replace(t.Context(), table, cache.State{Revision: revision, RefreshedAt: epoch()}, rows)
	if err != nil {
		t.Fatal(err)
	}

	return state
}

// listNames lists the names of the resources of a table in a scope.
func listNames(t *testing.T, store cache.Store, table cache.Table, scope string) []string {
	t.Helper()

	_, resources, err := store.List(t.Context(), table, scope)
	if err != nil {
		t.Fatal(err)
	}

	return names(t, resources...)
}

//nolint:paralleltest // The subtests share one database.
func TestPostgres(t *testing.T) {
	store := openTestStore(t)

	tests := []struct {
		name string
		test func(t *testing.T, store *cache.Postgres)
	}{
		{name: "empty table is not cached", test: testPostgresNotCached},
		{name: "unscoped table keeps its order", test: testPostgresOrder},
		{name: "scoped table is listed per scope", test: testPostgresScopes},
		{name: "missing resource is not found", test: testPostgresNotFound},
		{name: "replace keeps rows from a newer commit", test: testPostgresKeepsNewer},
		{name: "replace keeps rows of a newer version", test: testPostgresKeepsNewerVersion},
		{name: "replace removes rows that are gone", test: testPostgresRemovesRows},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			testCase.test(t, store)
		})
	}
}

func testPostgresNotCached(t *testing.T, store *cache.Postgres) {
	t.Helper()

	ctx := t.Context()

	_, err := store.State(ctx, cache.Clusters)
	if !errors.Is(err, cache.ErrNotCached) {
		t.Errorf("state: got error %v, want %v", err, cache.ErrNotCached)
	}

	_, _, err = store.List(ctx, cache.Clusters, "")
	if !errors.Is(err, cache.ErrNotCached) {
		t.Errorf("list: got error %v, want %v", err, cache.ErrNotCached)
	}

	_, _, err = store.Get(ctx, cache.Clusters, "", "cph02")
	if !errors.Is(err, cache.ErrNotCached) {
		t.Errorf("get: got error %v, want %v", err, cache.ErrNotCached)
	}
}

func testPostgresOrder(t *testing.T, store *cache.Postgres) {
	t.Helper()

	current := currentRevision()
	replace(t, store, cache.Services, current, row(t, "", "b"), row(t, "", "a"), row(t, "", "c"))

	if got := listNames(t, store, cache.Services, ""); !slices.Equal(got, []string{"b", "a", "c"}) {
		t.Fatalf("got %v, want the stored order", got)
	}

	state, resource, err := store.Get(t.Context(), cache.Services, "", "a")
	if err != nil || !slices.Equal(names(t, resource), []string{"a"}) {
		t.Fatalf("got %s, %v", resource, err)
	}

	if state.Revision.Commit != current.Commit || !state.Revision.CommittedAt.Equal(current.CommittedAt) ||
		!state.RefreshedAt.Equal(epoch()) {
		t.Fatalf("got state %+v", state)
	}
}

func testPostgresScopes(t *testing.T, store *cache.Postgres) {
	t.Helper()

	replace(t, store, cache.Instances, currentRevision(),
		row(t, "svc-b", "x"), row(t, "svc-a", "z"), row(t, "svc-a", "y"))

	tests := []struct {
		scope string
		want  []string
	}{
		{scope: "svc-a", want: []string{"z", "y"}},
		{scope: "svc-b", want: []string{"x"}},
		{scope: "svc-c", want: []string{}},
	}

	for _, testCase := range tests {
		if got := listNames(t, store, cache.Instances, testCase.scope); !slices.Equal(got, testCase.want) {
			t.Errorf("scope %s: got %v, want %v", testCase.scope, got, testCase.want)
		}
	}
}

func testPostgresNotFound(t *testing.T, store *cache.Postgres) {
	t.Helper()

	replace(t, store, cache.Instances, currentRevision(), row(t, "svc-a", "y"))

	tests := []struct {
		scope string
		name  string
	}{
		{scope: "svc-a", name: "missing"},
		{scope: "svc-b", name: "y"},
	}

	for _, testCase := range tests {
		state, _, err := store.Get(t.Context(), cache.Instances, testCase.scope, testCase.name)
		if !errors.Is(err, cache.ErrNotFound) {
			t.Errorf("%s/%s: got error %v, want %v", testCase.scope, testCase.name, err, cache.ErrNotFound)
		}

		if state.Revision.Commit != currentRevision().Commit {
			t.Errorf("%s/%s: got state %+v, want the stored state", testCase.scope, testCase.name, state)
		}
	}
}

func testPostgresKeepsNewer(t *testing.T, store *cache.Postgres) {
	t.Helper()

	replace(t, store, cache.Charts, newerRevision(), row(t, "", "new"))

	state := replace(t, store, cache.Charts, olderRevision(), row(t, "", "old"))
	if state.Revision.Commit != newerRevision().Commit {
		t.Fatalf("got state %+v, want the newer state", state)
	}

	if got := listNames(t, store, cache.Charts, ""); !slices.Equal(got, []string{"new"}) {
		t.Fatalf("got %v, want the rows of the newer commit", got)
	}
}

func testPostgresKeepsNewerVersion(t *testing.T, store *cache.Postgres) {
	t.Helper()

	ctx := t.Context()
	newer := cache.State{Revision: olderRevision(), RefreshedAt: epoch(), Version: 2}

	_, err := store.Replace(ctx, cache.Clusters, newer, []cache.Row{row(t, "", "v2")})
	if err != nil {
		t.Fatal(err)
	}

	older := cache.State{Revision: newerRevision(), RefreshedAt: epoch(), Version: 1}

	state, err := store.Replace(ctx, cache.Clusters, older, []cache.Row{row(t, "", "v1")})
	if err != nil {
		t.Fatal(err)
	}

	if state.Version != newer.Version || state.Revision.Commit != newer.Revision.Commit {
		t.Fatalf("got state %+v, want the state of the newer version", state)
	}

	stored, err := store.State(ctx, cache.Clusters)
	if err != nil || stored.Version != newer.Version {
		t.Fatalf("got stored state %+v, %v, want version %d", stored, err, newer.Version)
	}

	if got := listNames(t, store, cache.Clusters, ""); !slices.Equal(got, []string{"v2"}) {
		t.Fatalf("got %v, want the rows of the newer version", got)
	}
}

func testPostgresRemovesRows(t *testing.T, store *cache.Postgres) {
	t.Helper()

	replace(t, store, cache.Machines, currentRevision(), row(t, "", "a"), row(t, "", "b"))
	replace(t, store, cache.Machines, newerRevision(), row(t, "", "b"))

	if got := listNames(t, store, cache.Machines, ""); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("got %v, want only the new rows", got)
	}
}
