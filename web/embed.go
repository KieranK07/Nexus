// Package web embeds the built Vite frontend (web/dist) into the Go binary.
//
// The `all:` prefix ensures the embed pattern matches even when dist contains
// only the committed .gitkeep (a fresh checkout that hasn't run `vite build`
// yet), so `go build` always compiles. At runtime HasIndex reports whether a
// real build is present; the server serves a "run the build" fallback if not.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var distEmbed embed.FS

// Dist returns the embedded build output rooted at dist/.
func Dist() (fs.FS, error) {
	return fs.Sub(distEmbed, "dist")
}

// HasIndex reports whether a built index.html is embedded (i.e. `vite build`
// has been run before `go build`).
func HasIndex() bool {
	f, err := distEmbed.Open("dist/index.html")
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}
