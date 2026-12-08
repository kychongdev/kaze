//go:build !embedui

// Package web holds the built dashboard, so that the kaze binary can serve
// it without any file next to it.
//
// This is the build without the dashboard: see embed.go.
package web

import "io/fs"

// Dist returns the files of the built dashboard, with index.html at the
// root. hasUI is false in a binary built without the dashboard.
func Dist() (files fs.FS, hasUI bool) {
	return nil, false
}
