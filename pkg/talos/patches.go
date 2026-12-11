package talos

import (
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// PatchKind tells which nodes a patch applies to.
type PatchKind int

// Kinds of patches, by the prefix of their file name.
const (
	// PatchBase applies to all nodes, such as 00-dns.yaml.
	PatchBase PatchKind = iota
	// PatchControlPlane applies to the control plane, such as
	// 10-role-cp-oidc.yaml.
	PatchControlPlane
	// PatchWorker applies to the workers, such as 10-role-worker-disk.yaml.
	PatchWorker
	// PatchPool applies to a pool, such as 20-pool-pi5.yaml.
	PatchPool
)

// Patch is a config patch of a cluster.
type Patch struct {
	// Path is the path of the patch file.
	Path string
	// Kind tells which nodes the patch applies to.
	Kind PatchKind
	// Pool is the pool the patch applies to if it is a PatchPool.
	Pool string
	// Data is the content of the patch.
	Data []byte
}

var poolPatchPattern = regexp.MustCompile(`^20-pool-(.+)\.yaml$`)

// ClassifyPatch tells which nodes the patch at path applies to by the prefix
// of its file name. Patches without a known prefix apply to all nodes.
func ClassifyPatch(path string) Patch {
	base := filepath.Base(path)

	switch {
	case strings.HasPrefix(base, "00-"):
		return Patch{Path: path, Kind: PatchBase}
	case strings.HasPrefix(base, "10-role-cp"):
		return Patch{Path: path, Kind: PatchControlPlane}
	case strings.HasPrefix(base, "10-role-worker"):
		return Patch{Path: path, Kind: PatchWorker}
	default:
		match := poolPatchPattern.FindStringSubmatch(base)
		if match != nil {
			return Patch{Path: path, Kind: PatchPool, Pool: match[1]}
		}

		return Patch{Path: path, Kind: PatchBase}
	}
}

// loadPatches returns the patches of the cluster whose directory is fsys,
// sorted by name, with their paths in dir.
func loadPatches(fsys fs.FS, dir string) ([]Patch, error) {
	files, err := fs.Glob(fsys, path.Join(patchesDir, "*.yaml"))
	if err != nil {
		return nil, fmt.Errorf("failed to find patches: %w", err)
	}

	sort.Strings(files)

	patches := make([]Patch, len(files))

	for index, file := range files {
		data, err := fs.ReadFile(fsys, file)
		if err != nil {
			return nil, fmt.Errorf("failed to read patch %s: %w", file, err)
		}

		patches[index] = ClassifyPatch(filepath.Join(dir, filepath.FromSlash(file)))
		patches[index].Data = data
	}

	return patches, nil
}
