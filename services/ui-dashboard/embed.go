package uidashboard

import (
	"embed"
	"io/fs"
)

// WebDist embeds the compiled Dark Mode WCAG 2.1 AA SPA bundle produced by
// `npm --prefix web run build` in services/ui-dashboard/web/dist.
//
//go:embed all:web/dist
var WebDist embed.FS

// DistFS returns the embedded web/dist filesystem rooted at web/dist.
func DistFS() (fs.FS, error) {
	return fs.Sub(WebDist, "web/dist")
}
