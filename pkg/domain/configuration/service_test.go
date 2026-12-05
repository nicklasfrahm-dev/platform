package configuration_test

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

const (
	readmeFile = "README.md"
	chartFile  = "charts/dex/Chart.yaml"
)

var errRemoteDown = errors.New("remote down")

// fakeRepository serves commits from a map and counts remote operations.
type fakeRepository struct {
	mu      sync.Mutex
	commit  string
	files   fstest.MapFS
	heads   int
	fetches int
	err     error
}

func (r *fakeRepository) Head(context.Context) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.heads++

	return r.commit, r.err
}

func (r *fakeRepository) Fetch(context.Context) (*configuration.Snapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.fetches++
	if r.err != nil {
		return nil, r.err
	}

	return &configuration.Snapshot{FS: r.files, Revision: configuration.Revision{Commit: r.commit}}, nil
}

func (r *fakeRepository) set(commit string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.commit, r.err = commit, err
}

func (r *fakeRepository) counts() (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.heads, r.fetches
}

// clock is a manually advanced clock.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

func newTestService(t *testing.T, repo configuration.Repository) (*configuration.Service, *clock) {
	t.Helper()

	clk := &clock{now: time.Unix(1_700_000_000, 0)}
	svc := configuration.NewService(repo, slog.New(slog.DiscardHandler), time.Minute)
	configuration.SetClock(svc, clk.Now)

	return svc, clk
}

// waitForHeads waits until the repository has been revalidated count times,
// since revalidation runs in the background.
func waitForHeads(t *testing.T, repo *fakeRepository, count int) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)

	for {
		heads, _ := repo.counts()
		if heads == count {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("got %d heads, want %d", heads, count)
		}

		time.Sleep(5 * time.Millisecond)
	}
}

// assertCommit fails if the snapshot served by svc is not at commit.
func assertCommit(t *testing.T, svc *configuration.Service, commit string) {
	t.Helper()

	snapshot, err := svc.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if snapshot.Revision.Commit != commit {
		t.Fatalf("got commit %q, want %q", snapshot.Revision.Commit, commit)
	}
}

func TestServiceStaleWhileRevalidate(t *testing.T) {
	t.Parallel()

	repo := &fakeRepository{commit: "a", files: fstest.MapFS{"x": {Data: []byte("x")}}}
	svc, clk := newTestService(t, repo)

	if svc.Ready() {
		t.Fatal("service is ready before warm-up")
	}

	err := svc.Warm(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if !svc.Ready() {
		t.Fatal("service is not ready after warm-up")
	}

	revisions, unsubscribe := svc.Subscribe()
	defer unsubscribe()

	// A fresh snapshot is served without contacting the remote.
	assertCommit(t, svc, "a")

	if heads, fetches := repo.counts(); heads != 0 || fetches != 1 {
		t.Fatalf("got %d heads and %d fetches, want 0 and 1", heads, fetches)
	}

	// A stale snapshot of an unchanged branch is served and revalidated.
	clk.Advance(2 * time.Minute)
	assertCommit(t, svc, "a")
	waitForHeads(t, repo, 1)

	// A moved branch is fetched in the background and published.
	repo.set("b", nil)
	clk.Advance(2 * time.Minute)
	assertCommit(t, svc, "a")

	select {
	case revision := <-revisions:
		if revision.Commit != "b" {
			t.Fatalf("got published commit %q, want %q", revision.Commit, "b")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no revision published")
	}

	assertCommit(t, svc, "b")
}

func TestServiceServesStaleOnError(t *testing.T) {
	t.Parallel()

	repo := &fakeRepository{commit: "a", files: fstest.MapFS{}}
	svc, clk := newTestService(t, repo)

	err := svc.Warm(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	repo.set("a", errRemoteDown)
	clk.Advance(2 * time.Minute)
	assertCommit(t, svc, "a")
	waitForHeads(t, repo, 1)

	// Retries are throttled until maxAge has passed since the last attempt.
	assertCommit(t, svc, "a")
	time.Sleep(20 * time.Millisecond)

	if heads, _ := repo.counts(); heads != 1 {
		t.Fatalf("got %d heads, want 1", heads)
	}
}

func TestServiceUnavailable(t *testing.T) {
	t.Parallel()

	repo := &fakeRepository{err: errRemoteDown}
	svc, _ := newTestService(t, repo)

	_, err := svc.Snapshot(t.Context())
	if !errors.Is(err, configuration.ErrUnavailable) {
		t.Fatalf("got error %v, want %v", err, configuration.ErrUnavailable)
	}
}

// entry builds the entry expected at commit "a".
func entry(name, path string, kind configuration.EntryType, size int64) configuration.Entry {
	return configuration.Entry{
		APIVersion: meta.APIVersion,
		Kind:       configuration.KindEntry,
		Metadata:   meta.Object(name, "a"),
		Spec:       configuration.EntrySpec{Path: path, Type: kind},
		Status:     configuration.EntryStatus{Size: size},
	}
}

func TestServiceList(t *testing.T) {
	t.Parallel()

	repo := &fakeRepository{commit: "a", files: fstest.MapFS{
		chartFile:  {Data: []byte("name: dex")},
		readmeFile: {Data: []byte("readme")},
	}}
	svc, _ := newTestService(t, repo)

	tests := []struct {
		name    string
		dir     string
		want    []configuration.Entry
		wantErr error
	}{
		{
			name: "root",
			dir:  "",
			want: []configuration.Entry{
				entry(readmeFile, readmeFile, configuration.File, 6),
				entry("charts", "charts", configuration.Directory, 0),
			},
		},
		{
			name: "nested with slashes",
			dir:  "/charts/dex/",
			want: []configuration.Entry{
				entry("Chart.yaml", chartFile, configuration.File, 9),
			},
		},
		{name: "missing", dir: "nope", wantErr: configuration.ErrNotFound},
		{name: "traversal", dir: "../etc", wantErr: configuration.ErrInvalidPath},
		{name: "file", dir: readmeFile, wantErr: configuration.ErrInvalidPath},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			list, err := svc.List(t.Context(), testCase.dir)
			if !errors.Is(err, testCase.wantErr) {
				t.Fatalf("got error %v, want %v", err, testCase.wantErr)
			}

			if testCase.wantErr == nil && (list.Kind != configuration.KindEntryList || list.Metadata.ResourceVersion != "a") {
				t.Fatalf("unexpected list: %s %+v", list.Kind, list.Metadata)
			}

			if !reflect.DeepEqual(list.Items, testCase.want) && len(list.Items)+len(testCase.want) > 0 {
				t.Errorf("got %+v, want %+v", list.Items, testCase.want)
			}
		})
	}
}

func TestServiceReadFile(t *testing.T) {
	t.Parallel()

	repo := &fakeRepository{commit: "a", files: fstest.MapFS{chartFile: {Data: []byte("name: dex")}}}
	svc, _ := newTestService(t, repo)

	data, err := svc.ReadFile(t.Context(), chartFile)
	if err != nil {
		t.Fatal(err)
	}

	if string(data) != "name: dex" {
		t.Fatalf("got %q, want %q", data, "name: dex")
	}

	_, err = svc.ReadFile(t.Context(), "charts")
	if !errors.Is(err, configuration.ErrInvalidPath) {
		t.Fatalf("got error %v, want %v", err, configuration.ErrInvalidPath)
	}
}
