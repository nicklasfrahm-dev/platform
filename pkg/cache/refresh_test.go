package cache_test

import (
	"slices"
	"testing"
	"time"
)

// rebuiltName is the name of the item a refresh builds.
const rebuiltName = "rebuilt"

func TestRefreshSkipsFreshTables(t *testing.T) {
	t.Parallel()

	store := newMemoryStore()
	src := &source{revision: currentRevision(), items: []item{{Name: rebuiltName}}}
	fill(t, store, currentRevision(), epoch(), item{Name: "old"})

	// The table was refreshed after the change, such as by another replica.
	refreshed, err := newTestCollection(store, src).Refresh(t.Context(), epoch().Add(-time.Minute))
	if err != nil || refreshed {
		t.Fatalf("got %v, %v, want the fresh table to be kept", refreshed, err)
	}

	if loads := src.loads.Load(); loads != 0 {
		t.Fatalf("got %d loads, want none", loads)
	}
}

func TestRefreshRebuildsOlderTables(t *testing.T) {
	t.Parallel()

	store := newMemoryStore()
	src := &source{revision: currentRevision(), items: []item{{Name: rebuiltName}}}
	// The table is younger than the TTL, but older than the change.
	fill(t, store, currentRevision(), epoch().Add(-time.Hour), item{Name: "old"})

	collection := newTestCollection(store, src)

	refreshed, err := collection.Refresh(t.Context(), epoch().Add(-time.Minute))
	if err != nil || !refreshed {
		t.Fatalf("got %v, %v, want the table to be refreshed", refreshed, err)
	}

	got, state, err := collection.ListAll(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(got, []item{{Name: rebuiltName}}) || !state.RefreshedAt.Equal(epoch()) {
		t.Fatalf("got %v refreshed at %v, want the new items", got, state.RefreshedAt)
	}
}

func TestRefreshDoesNotJoinRefreshInFlight(t *testing.T) {
	t.Parallel()

	store := newMemoryStore()
	src := &source{revision: currentRevision(), release: make(chan struct{})}
	fill(t, store, currentRevision(), epoch().Add(-time.Hour))

	collection := newTestCollection(store, src)

	// A refresh that started before the change is still loading.
	inFlight := collection.StartRefresh(t.Context())

	done := make(chan error, 1)

	go func() {
		_, err := collection.Refresh(t.Context(), epoch().Add(-time.Minute))
		done <- err
	}()

	deadline := time.Now().Add(5 * time.Second)
	for src.loads.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatal("got no second load, want the refresh not to join the one in flight")
		}

		time.Sleep(10 * time.Millisecond)
	}

	close(src.release)
	<-inFlight

	err := <-done
	if err != nil {
		t.Fatal(err)
	}
}

func TestRefreshedSinceEmptyTable(t *testing.T) {
	t.Parallel()

	fresh, err := newTestCollection(newMemoryStore(), &source{}).RefreshedSince(t.Context(), epoch())
	if err != nil || fresh {
		t.Fatalf("got %v, %v, want an empty table to never be fresh", fresh, err)
	}
}
