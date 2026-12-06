package ui

import "embed"

// staticFiles contains the assets served at /app/static/.
//
// The scripts and fonts in static/vendor are copied verbatim from npm, so the
// UI does not depend on a CDN. The scripts are licensed under the Zero-Clause
// BSD license, the fonts under the SIL Open Font License, see their LICENSE
// files. To upgrade, replace a file, update its version in the file name and
// where it is referenced, and update its checksum:
//
//   - htmx.org@2.0.4/dist/htmx.min.js (sha256 e209dda5c8235479f3166defc7750e1dbcd5a5c1808b7792fc2e6733768fb447)
//   - htmx-ext-sse@2.2.2/sse.js (sha256 83eca6fa0611fe2b0bf1700b424b88b5eced38ef448ef9760a2ea08fbc875611)
//   - @fontsource-variable/inter@5.1.1/files/inter-latin-wght-normal.woff2
//     (sha256 f052ee44c3728dfd23aba8a4567150bc314d23903026fbb6ad089422c2df56af)
//   - @fontsource-variable/jetbrains-mono@5.1.2/files/jetbrains-mono-latin-wght-normal.woff2
//     (sha256 18be452724bfdc236c074ca94a249a7f41a86752c7d04ab258ce9ed5651f6a7e)
//   - @fontsource/jersey-10@5.1.1/files/jersey-10-latin-400-normal.woff2
//     (sha256 551800fbe66b7c18fe265af0421607f057ed9ed03abd194cfd60e0c79c16b03d)
//
// favicon.png follows the Dex favicon: "up" in Jersey 10 at 12px per font
// pixel, in white on a tile of the theme color #e91e63 with 48px corners,
// 256px square.
//
//go:embed static
var staticFiles embed.FS
