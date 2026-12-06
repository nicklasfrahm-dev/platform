package cache_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nicklasfrahm-dev/platform/pkg/cache"
)

// envTestDatabaseURL selects the database the PostgreSQL tests run against.
// Its tables are cleared before every test.
const envTestDatabaseURL = "UP_TEST_DATABASE_URL"

var (
	at      = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	older   = cache.Revision{Commit: "older", CommittedAt: at.Add(-time.Hour)}
	current = cache.Revision{Commit: "current", CommittedAt: at}
	newer   = cache.Revision{Commit: "newer", CommittedAt: at.Add(time.Hour)}
)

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
	defer conn.Close(ctx)

	_, err = conn.Exec(ctx, "TRUNCATE cache_state, services, instances, charts, clusters, machines")
	if err != nil {
		t.Fatal(err)
	}

	return store
}

// row returns a row whose data is a JSON object holding the name.
func row(scope, name string) cache.Row {
	data, _ := json.Marshal(map[string]string{"name": name})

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

func replace(ctx context.Context, t *testing.T, store cache.Store, table cache.Table, revision cache.Revision, rows ...cache.Row) cache.State {
	t.Helper()

	state, err := store.Replace(ctx, table, cache.State{Revision: revision, RefreshedAt: at}, rows)
	if err != nil {
		t.Fatal(err)
	}

	return state
}

//nolint:paralleltest // The subtests share one database.
func TestPostgres(t *testing.T) {
	store := openTestStore(t)

	t.Run("empty table is not cached", func(t *testing.T) {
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
	})

	t.Run("unscoped table keeps its order", func(t *testing.T) {
		ctx := t.Context()

		replace(ctx, t, store, cache.Services, current, row("", "b"), row("", "a"), row("", "c"))

		state, resources, err := store.List(ctx, cache.Services, "")
		if err != nil {
			t.Fatal(err)
		}

		if got := names(t, resources...); !slices.Equal(got, []string{"b", "a", "c"}) {
			t.Fatalf("got %v, want the stored order", got)
		}

		if state.Revision.Commit != current.Commit || !state.Revision.CommittedAt.Equal(current.CommittedAt) ||
			!state.RefreshedAt.Equal(at) {
			t.Fatalf("got state %+v", state)
		}

		_, resource, err := store.Get(ctx, cache.Services, "", "a")
		if err != nil || !slices.Equal(names(t, resource), []string{"a"}) {
			t.Fatalf("got %s, %v", resource, err)
		}
	})

	t.Run("scoped table is listed per scope", func(t *testing.T) {
		ctx := t.Context()

		replace(ctx, t, store, cache.Instances, current,
			row("svc-b", "x"), row("svc-a", "z"), row("svc-a", "y"))

		tests := []struct {
			scope string
			want  []string
		}{
			{scope: "svc-a", want: []string{"z", "y"}},
			{scope: "svc-b", want: []string{"x"}},
			{scope: "svc-c", want: []string{}},
		}

		for _, testCase := range tests {
			_, resources, err := store.List(ctx, cache.Instances, testCase.scope)
			if err != nil {
				t.Fatal(err)
			}

			if got := names(t, resources...); !slices.Equal(got, testCase.want) {
				t.Errorf("scope %s: got %v, want %v", testCase.scope, got, testCase.want)
			}
		}
	})

	t.Run("missing resource is not found", func(t *testing.T) {
		ctx := t.Context()

		replace(ctx, t, store, cache.Instances, current, row("svc-a", "y"))

		tests := []struct {
			scope string
			name  string
		}{
			{scope: "svc-a", name: "missing"},
			{scope: "svc-b", name: "y"},
		}

		for _, testCase := range tests {
			state, _, err := store.Get(ctx, cache.Instances, testCase.scope, testCase.name)
			if !errors.Is(err, cache.ErrNotFound) {
				t.Errorf("%s/%s: got error %v, want %v", testCase.scope, testCase.name, err, cache.ErrNotFound)
			}

			if state.Revision.Commit != current.Commit {
				t.Errorf("%s/%s: got state %+v, want the stored state", testCase.scope, testCase.name, state)
			}
		}
	})

	t.Run("replace keeps rows from a newer commit", func(t *testing.T) {
		ctx := t.Context()

		replace(ctx, t, store, cache.Charts, newer, row("", "new"))

		state := replace(ctx, t, store, cache.Charts, older, row("", "old"))
		if state.Revision.Commit != newer.Commit {
			t.Fatalf("got state %+v, want the newer state", state)
		}

		_, resources, err := store.List(ctx, cache.Charts, "")
		if err != nil {
			t.Fatal(err)
		}

		if got := names(t, resources...); !slices.Equal(got, []string{"new"}) {
			t.Fatalf("got %v, want the rows of the newer commit", got)
		}
	})

	t.Run("replace removes rows that are gone", func(t *testing.T) {
		ctx := t.Context()

		replace(ctx, t, store, cache.Machines, current, row("", "a"), row("", "b"))
		replace(ctx, t, store, cache.Machines, newer, row("", "b"))

		_, resources, err := store.List(ctx, cache.Machines, "")
		if err != nil {
			t.Fatal(err)
		}

		if got := names(t, resources...); !slices.Equal(got, []string{"b"}) {
			t.Fatalf("got %v, want only the new rows", got)
		}
	})
}
