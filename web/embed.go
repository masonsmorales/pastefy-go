// Package web holds the built Vue web app. The Docker build (and `npm run build` in frontend/) writes it to
// web/dist/app, and it is compiled into the server binary.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// FS returns the built web app (index.html and assets/).
func FS() fs.FS {
	sub, err := fs.Sub(dist, "dist/app")
	if err != nil {
		panic(err)
	}
	return sub
}
