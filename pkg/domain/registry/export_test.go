package registry

import (
	"io/fs"
	"time"
)

// Plan exports plan for tests.
func Plan(spec CleanupPolicySpec, versions []Version, inUse func(Version) bool, now time.Time) []Version {
	return plan(spec, versions, inUse, now)
}

// InUse reports which versions of an artifact of owner the files of fsys
// refer to.
func InUse(fsys fs.FS, owner, artifact string) (func(Version) bool, error) {
	refs, err := deployedReferences(fsys, owner)
	if err != nil {
		return nil, err
	}

	return refs.inUse(artifact), nil
}
