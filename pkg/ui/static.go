package ui

import "embed"

// staticFiles contains the assets served at /app/static/.
//
// The scripts in static/vendor are copied verbatim from npm, so the UI does
// not depend on a CDN. Both are licensed under the Zero-Clause BSD license.
// To upgrade, replace a file, update its version in the file name and in
// layouts/base.templ, and update its checksum:
//
//   - htmx.org@2.0.4/dist/htmx.min.js (sha256 e209dda5c8235479f3166defc7750e1dbcd5a5c1808b7792fc2e6733768fb447)
//   - htmx-ext-sse@2.2.2/sse.js (sha256 83eca6fa0611fe2b0bf1700b424b88b5eced38ef448ef9760a2ea08fbc875611)
//
//go:embed static
var staticFiles embed.FS
