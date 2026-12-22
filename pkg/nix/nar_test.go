package nix_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/nix"
)

// writeTree writes a tree with every kind of node a NAR holds below dir:
// regular files of lengths that need and don't need padding, an empty and
// an executable file, a symlink and nested directories, with names that sort
// differently by bytes and case-insensitively.
func writeTree(t *testing.T, dir string) {
	t.Helper()

	files := []struct {
		path     string
		contents string
		mode     os.FileMode
	}{
		{path: "a.txt", contents: "hello\n", mode: 0o644},
		{path: "B.txt", contents: "eight by", mode: 0o644},
		{path: "empty", contents: "", mode: 0o644},
		{path: "bin/run", contents: "#!/bin/sh\necho run\n", mode: 0o755},
		{path: "nested/deeper/file", contents: "nested", mode: 0o600},
	}

	for _, file := range files {
		path := filepath.Join(dir, file.path)

		err := os.MkdirAll(filepath.Dir(path), 0o750)
		if err != nil {
			t.Fatal(err)
		}

		err = os.WriteFile(path, []byte(file.contents), file.mode)
		if err != nil {
			t.Fatal(err)
		}

		// WriteFile only applies the mode to new files, filtered by the umask.
		err = os.Chmod(path, file.mode)
		if err != nil {
			t.Fatal(err)
		}
	}

	err := os.MkdirAll(filepath.Join(dir, "nested", "empty-dir"), 0o750)
	if err != nil {
		t.Fatal(err)
	}

	err = os.Symlink("../a.txt", filepath.Join(dir, "nested", "link"))
	if err != nil {
		t.Fatal(err)
	}
}

func TestHashPath(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeTree(t, dir)

	// The hashes are those of nix hash path --type sha256 --sri.
	tests := []struct {
		name string
		path string
		want string
	}{
		{name: "tree", path: dir, want: "sha256-QMLp0DkI3c2KrDpk/ovEKIu6/WSBlZEB4y6bvcKP5MU="},
		{
			name: "regular file", path: filepath.Join(dir, "a.txt"),
			want: "sha256-HDfQGvQL4ugGkd48w99EN3ppmvuxfGjwgJZLL9Bx/BM=",
		},
		{
			name: "executable file", path: filepath.Join(dir, "bin", "run"),
			want: "sha256-sAKyX9fqfcRRwXU9mGWrjf8jkek2wpnh1nw6zTXaIng=",
		},
		{
			name: "symlink", path: filepath.Join(dir, "nested", "link"),
			want: "sha256-dzJRG6k1gkmKyNYN7EQn9p39rAZJMYbHQvfLRZPI+iM=",
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got, err := nix.HashPath(testCase.path)
			if err != nil {
				t.Fatal(err)
			}

			if got != testCase.want {
				t.Errorf("got %s, want %s", got, testCase.want)
			}
		})
	}
}

func TestHashPathMissing(t *testing.T) {
	t.Parallel()

	_, err := nix.HashPath(filepath.Join(t.TempDir(), "missing"))
	if err == nil {
		t.Fatal("got no error for a missing path")
	}
}
