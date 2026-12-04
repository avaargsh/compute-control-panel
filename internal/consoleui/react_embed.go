//go:build ccp_react

package consoleui

import (
	"io/fs"

	webassets "github.com/avaargsh/compute-control-panel/web"
)

const reactBuildEnabled = true

// ReactAssets returns assets captured at build time, never a runtime directory.
func ReactAssets() (fs.FS, error) { return webassets.Assets() }
