package cache

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var (
	epoch   = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	older   = Revision{Commit: "older", CommittedAt: epoch.Add(-time.Hour)}
	current = Revision{Commit: "current", CommittedAt: epoch}
	newer   = Revision{Commit: "newer", CommittedAt: epoch.Add(time.Hour)}

	errLoad = errors.New("load failed")
)

// memoryStore is a Store backed by memory.
type memoryStore struct {
	mu     sync.Mutex
	states map[string]State
	rows   map[string][]Row
}

func newMemoryStore() *memoryStore {
	return &memoryStore{states: map[string]State{}, rows: map[string][]Row{}}
}

func (m *memoryStore) State(_ context.Context, table Table) (State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	state, ok := m.states[table.Name]
	if !ok {
		return State{}, ErrNotCached
	}

	return state, nil
}

func (m *memoryStore) Replace(_ context.Context, table Table, state State, rows []Row) (State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	stored, ok := m.states[table.Name]
	if ok && stored.Revision.CommittedAt.After(state.Revision.CommittedAt) {
		return stored, nil
	}

	m.states[table.Name], m.rows[table.Name] = state, slices.Clone(rows)

	return state, nil
}

func (m *memoryStore) List(_ context.Context, table Table, scope string) (State, []json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	state, ok := m.states[table.Name]
	if !ok {
		return State{}, nil, ErrNotCached
	}

	resources := []json.RawMessage{}

	for _, row := range m.rows[table.Name] {
		if table.Scope == "" || row.Scope == scope {
			resources = append(resources, row.Data)
		}
	}

	return state, resources, nil
}

func (m *memoryStore) Get(_ context.Context, table Table, scope, name string) (State, json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	state, ok := m.states[table.Name]
	if !ok {
		return State{}, nil, ErrNotCached
	}

	for _, row := range m.rows[table.Name] {
		if row.Scope == scope && row.Name == name {
			return state, row.Data, nil
		}
	}

	return state, nil, ErrNotFound
}

// item is a cached resource in tests.
type item struct {
	Group string `json:"group"`
	Name  string `json:"name"`
}

// source builds items from the revision it serves and counts the loads.
type source struct {
	mu       sync.Mutex
	revision Revision
	items    []item
	err      error
	loads    atomic.Int32
	// release blocks loads until it is closed, if set.
	release chan struct{}
}

func (s *source) Revision(context.Context) (Revision, error) {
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

var table = Table{Name: "items", Scope: "group"}

func newTestCollection(store Store, src *source) *Collection[item] {
	collection := NewCollection(
		Options{
			Store:    store,
			Revision: src.Revision,
			TTL:      DefaultTTL,
			Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		},
		table,
		src.load,
		func(resource item) (string, string) { return resource.Group, resource.Name },
	)
	collection.now = func() time.Time { return epoch }

	return collection
}

// fill stores items as if they had been cached at revision and refreshedAt.
func fill(t *testing.T, store Store, revision Revision, refreshedAt time.Time, items ...item) {
	t.Helper()

	rows := make([]Row, 0, len(items))

	for _, resource := range items {
		data, err := json.Marshal(resource)
		if err != nil {
			t.Fatal(err)
		}

		rows = append(rows, Row{Scope: resource.Group, Name: resource.Name, Data: data})
	}

	_, err := store.Replace(t.Context(), table, State{Revision: revision, RefreshedAt: refreshedAt}, rows)
	if err != nil {
		t.Fatal(err)
	}
}

func TestCollectionList(t *testing.T) {
	t.Parallel()

	cached := item{Group: "a", Name: "cached"}
	loaded := item{Group: "a", Name: "loaded"}

	tests := []struct {
		name string
		// stored are the cached items, if any.
		stored    *Revision
		storedAge time.Duration
		// served is the revision this replica serves.
		served    Revision
		loadErr   error
		want      []item
		wantRev   Revision
		wantLoads int32
		wantErr   error
	}{
		{
			name:      "empty table is refreshed",
			served:    current,
			want:      []item{loaded},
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
			name:      "fresh items are served",
			stored:    &current,
			storedAge: time.Minute,
			served:    current,
			want:      []item{cached},
			wantRev:   current,
		},
		{
			name:      "items from an older commit are refreshed first",
			stored:    &older,
			storedAge: time.Minute,
			served:    current,
			want:      []item{loaded},
			wantRev:   current,
			wantLoads: 1,
		},
		{
			name:      "items from an older commit are served if they cannot be refreshed",
			stored:    &older,
			storedAge: time.Minute,
			served:    current,
			loadErr:   errLoad,
			want:      []item{cached},
			wantRev:   older,
			wantLoads: 1,
		},
		{
			name:      "items from a newer commit of another replica are served",
			stored:    &newer,
			storedAge: time.Minute,
			served:    current,
			want:      []item{cached},
			wantRev:   newer,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			store := newMemoryStore()
			if testCase.stored != nil {
				fill(t, store, *testCase.stored, epoch.Add(-testCase.storedAge), cached)
			}

			src := &source{revision: testCase.served, items: []item{loaded}, err: testCase.loadErr}
			collection := newTestCollection(store, src)

			got, state, err := collection.List(t.Context(), "a")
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

	store := newMemoryStore()
	fill(t, store, current, epoch.Add(-DefaultTTL), item{Group: "a", Name: "stale"})

	src := &source{revision: current, items: []item{{Group: "a", Name: "fresh"}}, release: make(chan struct{})}
	collection := newTestCollection(store, src)

	// The stale items are served without waiting for the blocked refresh.
	got, _, err := collection.List(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(got, []item{{Group: "a", Name: "stale"}}) {
		t.Fatalf("got %v, want the stale items", got)
	}

	// Joining the refresh in flight does not start another one.
	result := collection.start(t.Context())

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

	if !slices.Equal(got, []item{{Group: "a", Name: "fresh"}}) || !state.RefreshedAt.Equal(epoch) {
		t.Fatalf("got %v refreshed at %v, want the fresh items", got, state.RefreshedAt)
	}
}

func TestCollectionDeduplicatesRefreshes(t *testing.T) {
	t.Parallel()

	src := &source{revision: current, items: []item{{Group: "a", Name: "x"}}, release: make(chan struct{})}
	collection := newTestCollection(newMemoryStore(), src)

	const readers = 10

	var wg sync.WaitGroup

	errs := make(chan error, readers)

	for range readers {
		wg.Go(func() {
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
	wg.Wait()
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
	fill(t, store, current, epoch, item{Group: "a", Name: "x"})

	collection := newTestCollection(store, &source{revision: current})

	got, _, err := collection.Get(t.Context(), "a", "x")
	if err != nil || got != (item{Group: "a", Name: "x"}) {
		t.Fatalf("got %v, %v", got, err)
	}

	_, _, err = collection.Get(t.Context(), "b", "x")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("got error %v, want %v", err, ErrNotFound)
	}
}
