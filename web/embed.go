// Package web embeds the built management console under dist/.
package web

import (
	"embed"
	"io/fs"
)

// The all: prefix includes dotfiles such as dist/.gitkeep so the directive
// compiles even before `pnpm build` has produced real assets.
//
//go:embed all:dist
var distFS embed.FS

// Dist returns the web console file system (web/dist).
func Dist() fs.FS {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}
