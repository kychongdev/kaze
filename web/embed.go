//go:build embedui

// Package web holds the built dashboard, so that the kaze binary can serve
// it without any file next to it.
//
// The dashboard is only part of a binary built with the embedui tag, after
// `npm run build` has filled web/dist. `make build` does both. Without the
// tag the package is empty, which keeps Go builds and tests independent of
// Node.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Dist returns the files of the built dashboard, with index.html at the
// root. hasUI is false in a binary built without the dashboard.
func Dist() (files fs.FS, hasUI bool) {
	files, err := fs.Sub(dist, "dist")
	if err != nil {
		return nil, false
	}

	return files, true
}
