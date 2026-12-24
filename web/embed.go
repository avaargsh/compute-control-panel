//go:build ccp_react

// Package webassets provides only the build-tagged, compiled React assets.
package webassets

import (
	"embed"
	"io/fs"
)

// The build fails if either entry or the asset directory is absent.
//
//go:embed dist/index.html dist/live.html dist/assets/*
var embedded embed.FS

func Assets() (fs.FS, error) {
	return fs.Sub(embedded, "dist")
}
