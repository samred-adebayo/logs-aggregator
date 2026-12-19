// Package web holds the hub's page: a SolidJS app whose source is in src/. Its
// compiled files, in dist/, are committed and put inside the hub binary here,
// so building or running the hub needs no Node (ADR 0031). After changing the
// page, run `vp build` in this folder and commit dist/.
package web

import (
	"embed"
	"io/fs"
)

//go:embed dist
var dist embed.FS

// Files returns the compiled page, rooted at dist: index.html and assets/.
func Files() fs.FS {
	files, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // "dist" is a valid path, so this cannot happen
	}
	return files
}
