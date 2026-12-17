package ui

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
)

const (
	// vendorDir holds files with their version in the name, which never
	// change under the same name.
	vendorDir = "vendor/"
	// cacheVendor lets browsers keep vendored files for a year without
	// asking again.
	cacheVendor = "public, max-age=31536000, immutable"
	// cacheRevalidate lets browsers keep other files but check them on every
	// use, which costs a 304 Not Modified while they are unchanged.
	cacheRevalidate = "no-cache"
	// etagLength is the number of hex digits of the content hash in ETags.
	etagLength = 16
)

// staticFiles contains the assets served at /app/static/.
//
// The scripts and fonts in static/vendor are copied verbatim from npm, so the
// UI does not depend on a CDN. The scripts are licensed under the Zero-Clause
// BSD license, the fonts under the SIL Open Font License, see their LICENSE
// files. To upgrade, replace a file, update its version in the file name and
// where it is referenced, and update its checksum:
//
//   - htmx.org@2.0.4/dist/htmx.min.js (sha256 e209dda5c8235479f3166defc7750e1dbcd5a5c1808b7792fc2e6733768fb447)
//   - htmx-ext-sse@2.2.4/sse.js (sha256 3b5992a541619babefc4c169505af474df5c3039da51e59b96ccf9241ecd61d2)
//   - idiomorph@0.8.0/dist/idiomorph-ext.min.js
//     (sha256 5811b9a7eda14878b7dab4378bf60432e1bb6f11fcfb970cc26540642650181e)
//   - @fontsource-variable/inter@5.1.1/files/inter-latin-wght-normal.woff2
//     (sha256 f052ee44c3728dfd23aba8a4567150bc314d23903026fbb6ad089422c2df56af)
//   - @fontsource-variable/jetbrains-mono@5.1.2/files/jetbrains-mono-latin-wght-normal.woff2
//     (sha256 18be452724bfdc236c074ca94a249a7f41a86752c7d04ab258ce9ed5651f6a7e)
//
// Vendored files are cached by browsers for a year, so their file names must
// change with their version.
//
// favicon.png follows the Dex favicon: "up" in the Jersey 10 pixel font
// (@fontsource/jersey-10@5.1.1, SIL Open Font License) at 12px per font
// pixel, in white on a tile of the theme color #e91e63 with 48px corners,
// 256px square. The wordmark atom draws the same word as an SVG.
//
//go:embed static
var staticFiles embed.FS

// staticHandler serves files with caching headers, so that reloads do not
// download them again. Vendored files are cached for good, all other files
// are revalidated by an ETag of their content.
func staticHandler(files fs.FS) (http.Handler, error) {
	etags := make(map[string]string)

	err := fs.WalkDir(files, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}

		data, err := fs.ReadFile(files, name)
		if err != nil {
			return fmt.Errorf("failed to read %s: %w", name, err)
		}

		sum := sha256.Sum256(data)
		etags[name] = `"` + hex.EncodeToString(sum[:])[:etagLength] + `"`

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to hash static files: %w", err)
	}

	server := http.FileServerFS(files)

	return http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		name := strings.TrimPrefix(req.URL.Path, "/")

		if etag, ok := etags[name]; ok {
			cache := cacheRevalidate
			if strings.HasPrefix(name, vendorDir) {
				cache = cacheVendor
			}

			// The file server answers If-None-Match with the ETag set here.
			writer.Header().Set("Cache-Control", cache)
			writer.Header().Set("ETag", etag)
		}

		server.ServeHTTP(writer, req)
	}), nil
}
