package ui

import "embed"

// staticFiles contains the assets served at /app/static/.
//
//go:embed static
var staticFiles embed.FS
