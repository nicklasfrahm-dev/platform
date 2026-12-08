package cache_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/cache"
)

var errLoad = errors.New("load failed")

// epoch is the time of the clock of collections in tests.
func epoch() time.Time {
	return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
}

// revision returns a revision committed offset after the epoch.
func revision(commit string, offset time.Duration) cache.Revision {
	return cache.Revision{Commit: commit, CommittedAt: epoch().Add(offset)}
}

// The revisions of the tests, in the order they were committed.
func olderRevision() cache.Revision   { return revision("older", -time.Hour) }
func currentRevision() cache.Revision { return revision("current", 0) }
func newerRevision() cache.Revision   { return revision("newer", time.Hour) }

// itemTable is the table of items, which are grouped.
func itemTable() cache.Table {
	return cache.Table{Name: "items", Scope: "group"}
}

// memoryStore is a Store backed by memory.
type memoryStore struct {
	mu     sync.Mutex
	states map[string]cache.State
	rows   map[string][]cache.Row
}

func newMemoryStore() *memoryStore {
	return &memoryStore{states: map[string]cache.State{}, rows: map[string][]cache.Row{}}
}

func (m *memoryStore) State(_ context.Context, table cache.Table) (cache.State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	state, ok := m.states[table.Name]
	if !ok {
		return cache.State{}, cache.ErrNotCached
	}

	return state, nil
}

func (m *memoryStore) Replace(
	_ context.Context, table cache.Table, state cache.State, rows []cache.Row,
) (cache.State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	stored, ok := m.states[table.Name]
	if ok && stored.Supersedes(state) {
		return stored, nil
	}

	m.states[table.Name], m.rows[table.Name] = state, slices.Clone(rows)

	return state, nil
}

func (m *memoryStore) List(_ context.Context, table cache.Table, scope string) (cache.State, []json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	state, ok := m.states[table.Name]
	if !ok {
		return cache.State{}, nil, cache.ErrNotCached
	}

	resources := []json.RawMessage{}

	for _, row := range m.rows[table.Name] {
		if table.Scope == "" || row.Scope == scope {
			resources = append(resources, row.Data)
		}
	}

	return state, resources, nil
}

func (m *memoryStore) Get(
	_ context.Context, table cache.Table, scope, name string,
) (cache.State, json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	state, ok := m.states[table.Name]
	if !ok {
		return cache.State{}, nil, cache.ErrNotCached
	}

	for _, row := range m.rows[table.Name] {
		if row.Scope == scope && row.Name == name {
			return state, row.Data, nil
		}
	}

	return state, nil, cache.ErrNotFound
}

// item is a cached resource in tests.
type item struct {
	Group string `json:"group"`
	Name  string `json:"name"`
}

// source builds items from the revision it serves and counts the loads.
type source struct {
	mu       sync.Mutex
	revision cache.Revision
	items    []item
	err      error
	loads    atomic.Int32
	// release blocks loads until it is closed, if set.
	release chan struct{}
}

func (s *source) Revision(context.Context) (cache.Revision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.revision, nil
}

func (s *source) load(context.Context) ([]item, string, error) {
	s.loads.Add(1)

	if s.release != nil {
		<-s.release
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.items), s.revision.Commit, s.err
}

func newTestCollection(store cache.Store, src *source) *cache.Collection[item] {
	return newTableCollection(store, src, itemTable())
}

// newTableCollection creates a collection of items stored in table.
func newTableCollection(store cache.Store, src *source, table cache.Table) *cache.Collection[item] {
	collection := cache.NewCollection(
		cache.Options{
			Store:    store,
			Revision: src.Revision,
			TTL:      cache.DefaultTTL,
			Logger:   slog.New(slog.DiscardHandler),
		},
		table,
		src.load,
		func(resource item) (string, string) { return resource.Group, resource.Name },
	)
	collection.SetClock(epoch)

	return collection
}

// fill stores items as if they had been cached from revision at refreshedAt.
func fill(t *testing.T, store cache.Store, revision cache.Revision, refreshedAt time.Time, items ...item) {
	t.Helper()

	fillState(t, store, cache.State{Revision: revision, RefreshedAt: refreshedAt}, items...)
}

// fillState stores items as if they had been cached with state.
func fillState(t *testing.T, store cache.Store, state cache.State, items ...item) {
	t.Helper()

	rows := make([]cache.Row, 0, len(items))

	for _, resource := range items {
		data, err := json.Marshal(resource)
		if err != nil {
			t.Fatal(err)
		}

		rows = append(rows, cache.Row{Scope: resource.Group, Name: resource.Name, Data: data})
	}

	_, err := store.Replace(t.Context(), itemTable(), state, rows)
	if err != nil {
		t.Fatal(err)
	}
}

// listCase is a read of a collection whose table may already hold an item.
type listCase struct {
	name string
	// stored is the revision of the cached item, if any.
	stored *cache.Revision
	// served is the revision this replica serves.
	served    cache.Revision
	loadErr   error
	want      []item
	wantRev   cache.Revision
	wantLoads int32
	wantErr   error
}

var (
	cachedItem = item{Group: "a", Name: "cached"} //nolint:gochecknoglobals // Shared by the test cases.
	loadedItem = item{Group: "a", Name: "loaded"} //nolint:gochecknoglobals // Shared by the test cases.
)

func listCases() []listCase {
	older, current, newer := olderRevision(), currentRevision(), newerRevision()

	return []listCase{
		{
			name:      "empty table is refreshed",
			served:    current,
			want:      []item{loadedItem},
			wantRev:   current,
			wantLoads: 1,
		},
		{
			name:      "empty table fails if it cannot be refreshed",
			served:    current,
			loadErr:   errLoad,
			wantLoads: 1,
			wantErr:   errLoad,
		},
		{
			name:    "fresh items are served",
			stored:  &current,
			served:  current,
			want:    []item{cachedItem},
			wantRev: current,
		},
		{
			name:      "items from an older commit are refreshed first",
			stored:    &older,
			served:    current,
			want:      []item{loadedItem},
			wantRev:   current,
			wantLoads: 1,
		},
		{
			name:      "items from an older commit are served if they cannot be refreshed",
			stored:    &older,
			served:    current,
			loadErr:   errLoad,
			want:      []item{cachedItem},
			wantRev:   older,
			wantLoads: 1,
		},
		{
			name:    "items from a newer commit of another replica are served",
			stored:  &newer,
			served:  current,
			want:    []item{cachedItem},
			wantRev: newer,
		},
	}
}

func TestCollectionList(t *testing.T) {
	t.Parallel()

	for _, testCase := range listCases() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			store := newMemoryStore()
			if testCase.stored != nil {
				fill(t, store, *testCase.stored, epoch().Add(-time.Minute), cachedItem)
			}

			src := &source{revision: testCase.served, items: []item{loadedItem}, err: testCase.loadErr}

			got, state, err := newTestCollection(store, src).List(t.Context(), "a")
			if !errors.Is(err, testCase.wantErr) {
				t.Fatalf("got error %v, want %v", err, testCase.wantErr)
			}

			if !slices.Equal(got, testCase.want) {
				t.Errorf("got %v, want %v", got, testCase.want)
			}

			if state.Revision != testCase.wantRev {
				t.Errorf("got revision %v, want %v", state.Revision, testCase.wantRev)
			}

			if loads := src.loads.Load(); loads != testCase.wantLoads {
				t.Errorf("got %d loads, want %d", loads, testCase.wantLoads)
			}
		})
	}
}

func TestCollectionServesStaleWhileRevalidating(t *testing.T) {
	t.Parallel()

	stale, fresh := item{Group: "a", Name: "stale"}, item{Group: "a", Name: "fresh"}

	store := newMemoryStore()
	fill(t, store, currentRevision(), epoch().Add(-cache.DefaultTTL), stale)

	src := &source{revision: currentRevision(), items: []item{fresh}, release: make(chan struct{})}
	collection := newTestCollection(store, src)

	// The stale items are served without waiting for the blocked refresh.
	got, _, err := collection.List(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(got, []item{stale}) {
		t.Fatalf("got %v, want the stale items", got)
	}

	// Joining the refresh in flight does not start another one.
	result := collection.StartRefresh(t.Context())

	close(src.release)

	if (<-result).Err != nil {
		t.Fatal("refresh failed")
	}

	if loads := src.loads.Load(); loads != 1 {
		t.Fatalf("got %d loads, want 1", loads)
	}

	got, state, err := collection.List(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(got, []item{fresh}) || !state.RefreshedAt.Equal(epoch()) {
		t.Fatalf("got %v refreshed at %v, want the fresh items", got, state.RefreshedAt)
	}
}

func TestCollectionDeduplicatesRefreshes(t *testing.T) {
	t.Parallel()

	src := &source{revision: currentRevision(), items: []item{{Group: "a", Name: "x"}}, release: make(chan struct{})}
	collection := newTestCollection(newMemoryStore(), src)

	const readers = 10

	var group sync.WaitGroup

	errs := make(chan error, readers)

	for range readers {
		group.Go(func() {
			_, _, err := collection.List(t.Context(), "a")
			errs <- err
		})
	}

	// Let all readers wait for the refresh before it completes.
	for src.loads.Load() == 0 {
		time.Sleep(time.Millisecond)
	}

	time.Sleep(10 * time.Millisecond)
	close(src.release)
	group.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	if loads := src.loads.Load(); loads != 1 {
		t.Fatalf("got %d loads, want 1", loads)
	}
}

func TestCollectionGet(t *testing.T) {
	t.Parallel()

	store := newMemoryStore()
	fill(t, store, currentRevision(), epoch(), item{Group: "a", Name: "x"})

	collection := newTestCollection(store, &source{revision: currentRevision()})

	got, _, err := collection.Get(t.Context(), "a", "x")
	if err != nil || got != (item{Group: "a", Name: "x"}) {
		t.Fatalf("got %v, %v", got, err)
	}

	_, _, err = collection.Get(t.Context(), "b", "x")
	if !errors.Is(err, cache.ErrNotFound) {
		t.Fatalf("got error %v, want %v", err, cache.ErrNotFound)
	}
}

func TestStateSupersedes(t *testing.T) {
	t.Parallel()

	older, current := olderRevision(), currentRevision()

	tests := []struct {
		name         string
		stored, next cache.State
		want         bool
	}{
		{
			name:   "newer commit is kept",
			stored: cache.State{Revision: current},
			next:   cache.State{Revision: older},
			want:   true,
		},
		{
			name:   "older commit is replaced",
			stored: cache.State{Revision: older},
			next:   cache.State{Revision: current},
		},
		{
			name:   "newer version is kept even from an older commit",
			stored: cache.State{Revision: older, Version: 2},
			next:   cache.State{Revision: current, Version: 1},
			want:   true,
		},
		{
			name:   "older version is replaced even from a newer commit",
			stored: cache.State{Revision: current, Version: 1},
			next:   cache.State{Revision: older, Version: 2},
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if got := testCase.stored.Supersedes(testCase.next); got != testCase.want {
				t.Errorf("got %t, want %t", got, testCase.want)
			}
		})
	}
}

func TestCollectionRefreshesOlderVersions(t *testing.T) {
	t.Parallel()

	const version = 1

	tests := []struct {
		name        string
		stored      int
		want        item
		wantVersion int
		wantLoads   int32
	}{
		{name: "older version is refreshed first", stored: 0, want: loadedItem, wantVersion: version, wantLoads: 1},
		{name: "same version is served", stored: version, want: cachedItem, wantVersion: version},
		{name: "newer version of another replica is served", stored: version + 1, want: cachedItem, wantVersion: version + 1},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			store := newMemoryStore()
			fillState(t, store, cache.State{
				Revision:    currentRevision(),
				RefreshedAt: epoch(),
				Version:     testCase.stored,
			}, cachedItem)

			table := itemTable()
			table.Version = version

			src := &source{revision: currentRevision(), items: []item{loadedItem}}

			got, state, err := newTableCollection(store, src, table).List(t.Context(), "a")
			if err != nil {
				t.Fatal(err)
			}

			if !slices.Equal(got, []item{testCase.want}) || state.Version != testCase.wantVersion {
				t.Errorf("got %v at version %d, want %v at version %d", got, state.Version, testCase.want, testCase.wantVersion)
			}

			if loads := src.loads.Load(); loads != testCase.wantLoads {
				t.Errorf("got %d loads, want %d", loads, testCase.wantLoads)
			}
		})
	}
}

func TestCollectionListAll(t *testing.T) {
	t.Parallel()

	other := item{Group: "b", Name: "other"}

	store := newMemoryStore()
	fill(t, store, currentRevision(), epoch(), other, cachedItem)

	src := &source{revision: currentRevision()}

	got, _, err := newTestCollection(store, src).ListAll(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if want := []item{other, cachedItem}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v in the stored order", got, want)
	}
}
