package gomodule_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/nicklasfrahm-dev/platform/pkg/gomodule"
	"golang.org/x/mod/module"
	"golang.org/x/mod/zip"
)

const (
	depPath   = "example.com/dep"
	depMinor  = "v1.0.0"
	depLatest = "v1.1.0"
)

// writeProxy writes a module proxy that serves depPath at depMinor and
// depLatest to a directory and returns its GOPROXY URL.
func writeProxy(t *testing.T) string {
	t.Helper()

	proxy := t.TempDir()
	versionDir := filepath.Join(proxy, filepath.FromSlash(depPath), "@v")

	err := os.MkdirAll(versionDir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	goMod := "module " + depPath + "\n\ngo 1.22\n"

	for _, version := range []string{depMinor, depLatest} {
		src := t.TempDir()
		files := map[string]string{
			"go.mod": goMod,
			"dep.go": "package dep\n\n// Version is the version of the module.\nconst Version = \"" + version + "\"\n",
		}

		for name, contents := range files {
			err = os.WriteFile(filepath.Join(src, name), []byte(contents), 0o600)
			if err != nil {
				t.Fatal(err)
			}
		}

		var archive bytes.Buffer

		err = zip.CreateFromDir(&archive, module.Version{Path: depPath, Version: version}, src)
		if err != nil {
			t.Fatal(err)
		}

		proxied := map[string]string{
			version + ".info": `{"Version":"` + version + `","Time":"2026-01-01T00:00:00Z"}`,
			version + ".mod":  goMod,
			version + ".zip":  archive.String(),
		}

		for name, contents := range proxied {
			err = os.WriteFile(filepath.Join(versionDir, name), []byte(contents), 0o600)
			if err != nil {
				t.Fatal(err)
			}
		}
	}

	err = os.WriteFile(filepath.Join(versionDir, "list"), []byte(depMinor+"\n"+depLatest+"\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	return "file://" + filepath.ToSlash(proxy)
}

// newToolchain creates a toolchain that resolves modules from a proxy of
// its own, or skips the test if the go command is not installed.
func newToolchain(t *testing.T) *gomodule.Toolchain {
	t.Helper()

	toolchain, err := gomodule.NewToolchain(t.TempDir(),
		gomodule.WithEnv("GOPROXY="+writeProxy(t), "GOSUMDB=off"))
	if errors.Is(err, gomodule.ErrNoGo) {
		t.Skip("go command not installed")
	}

	if err != nil {
		t.Fatal(err)
	}

	return toolchain
}

// mainModule is a module that requires depPath at depMinor.
func mainModule() fstest.MapFS {
	return fstest.MapFS{
		"go.mod": {Data: []byte("module example.com/main\n\ngo 1.22\n\nrequire " + depPath + " " + depMinor + "\n")},
		"main.go": {Data: []byte("package main\n\nimport \"" + depPath + "\"\n\n" +
			"func main() { println(dep.Version) }\n")},
		"cmd/README.md": {Data: []byte("Nested files are copied too.\n")},
	}
}

func TestToolchainUpgrade(t *testing.T) {
	t.Parallel()

	toolchain := newToolchain(t)

	latest, err := toolchain.Upgrade(t.Context(), mainModule(), depPath, depLatest)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(latest.GoMod), depPath+" "+depLatest) {
		t.Errorf("got go.mod\n%s\nwant it to require %s %s", latest.GoMod, depPath, depLatest)
	}

	if !strings.Contains(string(latest.GoSum), depPath+" "+depLatest+" h1:") {
		t.Errorf("got go.sum\n%s\nwant a hash of %s %s", latest.GoSum, depPath, depLatest)
	}

	if !strings.HasPrefix(latest.VendorHash, "sha256-") {
		t.Errorf("got vendorHash %q, want an SRI hash", latest.VendorHash)
	}

	unchanged, err := toolchain.Upgrade(t.Context(), mainModule(), depPath, depMinor)
	if err != nil {
		t.Fatal(err)
	}

	if unchanged.VendorHash == latest.VendorHash {
		t.Errorf("got vendorHash %s for both versions, want them to differ", latest.VendorHash)
	}
}

func TestToolchainRequire(t *testing.T) {
	t.Parallel()

	latest, err := newToolchain(t).Require(t.Context(), mainModule(), depPath, depLatest)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(latest.GoMod), depPath+" "+depLatest) {
		t.Errorf("got go.mod\n%s\nwant it to require %s %s", latest.GoMod, depPath, depLatest)
	}

	if !strings.Contains(string(latest.GoSum), depPath+" "+depLatest+" h1:") {
		t.Errorf("got go.sum\n%s\nwant a hash of %s %s", latest.GoSum, depPath, depLatest)
	}

	if latest.VendorHash != "" {
		t.Errorf("got vendorHash %q, want none", latest.VendorHash)
	}
}

func TestToolchainUpgradeUnknownVersion(t *testing.T) {
	t.Parallel()

	_, err := newToolchain(t).Upgrade(t.Context(), mainModule(), depPath, "v9.9.9")
	if err == nil {
		t.Fatal("got no error for a version the proxy does not serve")
	}
}
