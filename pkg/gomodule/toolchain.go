// Package gomodule upgrades the requirements of Go modules with the go
// command and computes the vendorHash Nix builds them with.
package gomodule

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/nicklasfrahm-dev/platform/pkg/nix"
)

const (
	// goModFile and goSumFile are the files of a module that pin its
	// requirements.
	goModFile = "go.mod"
	goSumFile = "go.sum"
	// vendorDir is where the module is vendored to, next to its copy.
	vendorDir = "vendor"
	// dirMode and fileMode are the modes of the copy of a module, which only
	// the go command of this process reads.
	dirMode  = 0o750
	fileMode = 0o600
)

// ErrNoGo is returned if the go command is not installed.
var ErrNoGo = errors.New("go command not found")

// Upgrade is a module whose requirement was upgraded: its new go.mod and
// go.sum and the vendorHash of buildGoModule for them.
type Upgrade struct {
	GoMod      []byte
	GoSum      []byte
	VendorHash string
}

// Toolchain upgrades modules with the go command, sharing a module cache
// between upgrades.
type Toolchain struct {
	goCommand string
	cacheDir  string
	env       []string
}

// Option configures a Toolchain.
type Option func(*Toolchain)

// WithEnv sets environment variables of the go command, such as GOPROXY,
// over those of the process.
func WithEnv(env ...string) Option {
	return func(t *Toolchain) {
		t.env = append(t.env, env...)
	}
}

// NewToolchain creates a toolchain that runs the go command on the PATH and
// keeps its module and build caches in cacheDir.
func NewToolchain(cacheDir string, opts ...Option) (*Toolchain, error) {
	goCommand, err := exec.LookPath("go")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoGo, err)
	}

	toolchain := &Toolchain{goCommand: goCommand, cacheDir: cacheDir}
	for _, opt := range opts {
		opt(toolchain)
	}

	return toolchain, nil
}

// Upgrade requires module at version in the module whose files src holds,
// as go get and go mod tidy do, and vendors it, as buildGoModule does, to
// compute its vendorHash. src is left unchanged.
func (t *Toolchain) Upgrade(ctx context.Context, src fs.FS, module, version string) (Upgrade, error) {
	return t.upgrade(ctx, src, module, version, true)
}

// Require requires module at version in the module whose files src holds,
// as go get and go mod tidy do, for modules that Nix does not build, which
// have no vendorHash. src is left unchanged.
func (t *Toolchain) Require(ctx context.Context, src fs.FS, module, version string) (Upgrade, error) {
	return t.upgrade(ctx, src, module, version, false)
}

// upgrade requires module at version in a copy of src and, if vendor is set,
// computes the vendorHash of the copy.
func (t *Toolchain) upgrade(ctx context.Context, src fs.FS, module, version string, vendor bool) (Upgrade, error) {
	workDir, err := os.MkdirTemp("", "gomodule-")
	if err != nil {
		return Upgrade{}, fmt.Errorf("failed to create work directory: %w", err)
	}

	defer func() { _ = os.RemoveAll(workDir) }()

	moduleDir := filepath.Join(workDir, "module")

	err = copyFS(moduleDir, src)
	if err != nil {
		return Upgrade{}, err
	}

	commands := [][]string{
		{"get", module + "@" + version},
		{"mod", "tidy"},
	}

	if vendor {
		commands = append(commands, []string{"mod", "vendor", "-o", filepath.Join(workDir, vendorDir)})
	}

	for _, args := range commands {
		err = t.run(ctx, moduleDir, args...)
		if err != nil {
			return Upgrade{}, err
		}
	}

	goMod, err := os.ReadFile(filepath.Join(moduleDir, goModFile)) //nolint:gosec // The copy made above.
	if err != nil {
		return Upgrade{}, fmt.Errorf("failed to read upgraded %s: %w", goModFile, err)
	}

	goSum, err := os.ReadFile(filepath.Join(moduleDir, goSumFile)) //nolint:gosec // The copy made above.
	if err != nil {
		return Upgrade{}, fmt.Errorf("failed to read upgraded %s: %w", goSumFile, err)
	}

	if !vendor {
		return Upgrade{GoMod: goMod, GoSum: goSum}, nil
	}

	vendorHash, err := nix.HashPath(filepath.Join(workDir, vendorDir))
	if err != nil {
		return Upgrade{}, fmt.Errorf("failed to hash vendored modules: %w", err)
	}

	return Upgrade{GoMod: goMod, GoSum: goSum, VendorHash: vendorHash}, nil
}

// run runs the go command with args in dir.
func (t *Toolchain) run(ctx context.Context, dir string, args ...string) error {
	//nolint:gosec // The go command of the PATH, with the module and version to upgrade to.
	cmd := exec.CommandContext(ctx, t.goCommand, args...)
	cmd.Dir = dir
	// The module is built as buildGoModule builds it: without a workspace,
	// a configuration file or a toolchain other than the installed one, and
	// with a module cache that can be cleaned up.
	cmd.Env = append(os.Environ(),
		"GOENV=off",
		"GOWORK=off",
		"GOTOOLCHAIN=local",
		"GOFLAGS=-mod=mod -modcacherw",
		"CGO_ENABLED=0",
		"GOPATH="+filepath.Join(t.cacheDir, "path"),
		"GOMODCACHE="+filepath.Join(t.cacheDir, "mod"),
		"GOCACHE="+filepath.Join(t.cacheDir, "build"),
	)
	cmd.Env = append(cmd.Env, t.env...)

	var output bytes.Buffer

	cmd.Stdout = &output
	cmd.Stderr = &output

	err := cmd.Run()
	if err != nil {
		return fmt.Errorf("failed to run go %v: %w: %s", args, err, bytes.TrimSpace(output.Bytes()))
	}

	return nil
}

// copyFS copies the directories and regular files of src to dir.
func copyFS(dir string, src fs.FS) error {
	err := fs.WalkDir(src, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		target := filepath.Join(dir, filepath.FromSlash(path))

		if entry.IsDir() {
			return os.MkdirAll(target, dirMode)
		}

		if !entry.Type().IsRegular() {
			return nil
		}

		contents, err := fs.ReadFile(src, path)
		if err != nil {
			return fmt.Errorf("failed to read %s: %w", path, err)
		}

		return os.WriteFile(target, contents, fileMode)
	})
	if err != nil {
		return fmt.Errorf("failed to copy module: %w", err)
	}

	return nil
}
