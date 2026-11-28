package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var distFS embed.FS

// DistFS returns the built dashboard with index.html at its root.
func DistFS() (fs.FS, error) {
	return fs.Sub(distFS, "dist")
}
