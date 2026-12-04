// Package web holds the settings page's files: plain HTML, CSS and
// JavaScript, embedded into the binary (ADR-0014, ADR-0072). There is no
// framework and no build step.
package web

import (
	"embed"
	"io/fs"
)

//go:embed static
var content embed.FS

// Static returns the page's files: index.html, app.css and the scripts.
func Static() fs.FS {
	sub, err := fs.Sub(content, "static")
	if err != nil {
		panic(err) // the folder is embedded, so it exists
	}
	return sub
}
