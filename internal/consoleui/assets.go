// Package consoleui owns the shared, dependency-free Console browser assets.
// It does not create a listener, select a data source or authorize requests.
package consoleui

import (
	"embed"
	"io/fs"
)

//go:embed assets/*
var embedded embed.FS

// Assets exposes the read-only embedded UI. Mounting and authentication
// remain the responsibility of the caller. The current entry page is Demo-only.
func Assets() (fs.FS, error) {
	return fs.Sub(embedded, "assets")
}
