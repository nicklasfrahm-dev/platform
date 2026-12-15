package dir_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content"
	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content/dir"
)

const helloFile = "posts/hello.md"

func TestStoreSave(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	store, err := dir.New(root)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}

	before, err := store.Snapshot(t.Context())
	if err != nil {
		t.Fatalf("failed to take snapshot: %v", err)
	}

	proposal, err := store.Save(t.Context(), content.Change{
		Entry: "posts/hello",
		Files: map[string][]byte{helloFile: []byte("hello")},
	})
	if err != nil || proposal != nil {
		t.Fatalf("got proposal %v and error %v, want the change published", proposal, err)
	}

	after, err := store.Snapshot(t.Context())
	if err != nil {
		t.Fatalf("failed to take snapshot: %v", err)
	}

	if after.Revision == before.Revision {
		t.Fatal("revision did not change")
	}

	data, err := fs.ReadFile(after.FS, helloFile)
	if err != nil || string(data) != "hello" {
		t.Fatalf("got %q and error %v, want the saved file", data, err)
	}
}

func TestStoreDelete(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	store, err := dir.New(root)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}

	_, err = store.Save(t.Context(), content.Change{Files: map[string][]byte{helloFile: []byte("hello")}})
	if err != nil {
		t.Fatalf("failed to save file: %v", err)
	}

	_, err = store.Save(t.Context(), content.Change{Files: map[string][]byte{helloFile: nil}})
	if err != nil {
		t.Fatalf("failed to delete file: %v", err)
	}

	_, err = os.Stat(filepath.Join(root, "posts", "hello.md"))
	if !os.IsNotExist(err) {
		t.Fatalf("got error %v, want the file deleted", err)
	}

	// Deleting a missing file is not an error.
	_, err = store.Save(t.Context(), content.Change{Files: map[string][]byte{helloFile: nil}})
	if err != nil {
		t.Fatalf("failed to delete missing file: %v", err)
	}
}

func TestStoreSaveRejectsPathsOutsideRoot(t *testing.T) {
	t.Parallel()

	store, err := dir.New(t.TempDir())
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}

	for _, name := range []string{"../escape.md", "/etc/passwd", "posts/../../escape.md", "."} {
		_, err := store.Save(t.Context(), content.Change{Files: map[string][]byte{name: []byte("x")}})
		if err == nil {
			t.Errorf("saved %q outside of the content directory", name)
		}
	}
}

func TestNewRequiresDirectory(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "file")

	err := os.WriteFile(file, nil, 0o600)
	if err != nil {
		t.Fatalf("failed to write file: %v", err)
	}

	for _, root := range []string{file, filepath.Join(t.TempDir(), "missing")} {
		_, err := dir.New(root)
		if err == nil {
			t.Errorf("created store for %s", root)
		}
	}
}
