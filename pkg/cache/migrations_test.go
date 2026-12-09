package cache_test

import (
	"io/fs"
	"strconv"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/cache"
)

// TestMigrationVersions fails if two migrations share a version, which goose
// only reports when it migrates a database. Migrations that were added on
// different branches easily end up with the same version.
func TestMigrationVersions(t *testing.T) {
	t.Parallel()

	entries, err := fs.ReadDir(cache.Migrations(), "migrations")
	if err != nil {
		t.Fatal(err)
	}

	seen := make(map[int]string, len(entries))

	for _, entry := range entries {
		prefix, _, _ := strings.Cut(entry.Name(), "_")

		version, err := strconv.Atoi(prefix)
		if err != nil {
			t.Fatalf("migration %s does not start with a version: %v", entry.Name(), err)
		}

		if other, ok := seen[version]; ok {
			t.Fatalf("migrations %s and %s share version %d", other, entry.Name(), version)
		}

		seen[version] = entry.Name()
	}
}
