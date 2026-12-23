package talosrelease

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"golang.org/x/mod/semver"
)

const (
	// DefaultTalosContentURL serves the files of siderolabs/talos at a
	// revision, as <url>/<revision>/<path>.
	DefaultTalosContentURL = "https://raw.githubusercontent.com/siderolabs/talos"
	// pkgsFile holds the siderolabs/pkgs version of a Talos release.
	pkgsFile = "pkg/machinery/gendata/data/pkgs"
	// maxPkgsSize is the most of pkgsFile that is read, a version and a
	// newline.
	maxPkgsSize = 256
)

// ErrPkgs is returned if the pkgs version of a Talos release cannot be read.
var ErrPkgs = errors.New("failed to read pkgs version")

// TalosPkgs reads the siderolabs/pkgs version of a Talos release from
// pkg/machinery/gendata/data/pkgs in siderolabs/talos at its tag.
type TalosPkgs struct {
	client     *http.Client
	contentURL string
}

var _ PkgsSource = (*TalosPkgs)(nil)

// NewTalosPkgs creates a source that fetches the files of siderolabs/talos
// from contentURL, such as DefaultTalosContentURL, with client.
func NewTalosPkgs(client *http.Client, contentURL string) *TalosPkgs {
	return &TalosPkgs{client: client, contentURL: strings.TrimSuffix(contentURL, "/")}
}

// PkgsVersion implements PkgsSource.
func (p *TalosPkgs) PkgsVersion(ctx context.Context, talosVersion string) (string, error) {
	// The version is part of the URL, so only versions are accepted.
	if !semver.IsValid(talosVersion) {
		return "", fmt.Errorf("%w: %q is not a version", ErrPkgs, talosVersion)
	}

	url := p.contentURL + "/" + talosVersion + "/" + pkgsFile

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrPkgs, err)
	}

	resp, err := p.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrPkgs, err)
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: GET %s: %s", ErrPkgs, url, resp.Status)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPkgsSize+1))
	if err != nil {
		return "", fmt.Errorf("%w: GET %s: %w", ErrPkgs, url, err)
	}

	version := string(bytes.TrimSpace(body))
	if len(body) > maxPkgsSize || version == "" || strings.ContainsAny(version, " \t\r\n\"\\") {
		return "", fmt.Errorf("%w: GET %s: %q is not a version", ErrPkgs, url, version)
	}

	return version, nil
}
