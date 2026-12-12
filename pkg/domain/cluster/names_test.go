package cluster_test

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
)

// TestClusterNamesIncludeEnvironment checks that every cluster of the
// repository is named <environment>-<location> after its directory in
// deploy/clusters, such as prd-cph02, so that up always shows the environment.
func TestClusterNamesIncludeEnvironment(t *testing.T) {
	t.Parallel()

	fsys := os.DirFS(filepath.Join("..", "..", ".."))

	metas, err := cluster.ReadMetas(fsys)
	if err != nil {
		t.Fatal(err)
	}

	if len(metas) == 0 {
		t.Fatal("found no clusters in the repository")
	}

	for _, meta := range metas {
		if meta.Name != meta.Dir {
			t.Errorf("cluster in clusters/%s is named %q, want %q", meta.Dir, meta.Name, meta.Dir)
		}

		environment, location, ok := strings.Cut(meta.Dir, "-")
		if !ok || environment == "" || location == "" {
			t.Errorf("cluster %s is not named <environment>-<location>", meta.Dir)
		}

		info, err := fs.Stat(fsys, path.Join("deploy", "clusters", meta.Dir))
		if err != nil || !info.IsDir() {
			t.Errorf("cluster %s has no directory deploy/clusters/%s", meta.Dir, meta.Dir)
		}
	}
}
