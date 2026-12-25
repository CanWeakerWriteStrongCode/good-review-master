package server

import "embed"

//go:embed static/frontend
var frontendFS embed.FS

//go:embed static/platform
var platformConsoleFS embed.FS
