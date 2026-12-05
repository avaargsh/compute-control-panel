//go:build !ccp_react

package consoleui

import (
	"errors"
	"io/fs"
)

const reactBuildEnabled = false

// ReactAssets refuses React mode in binaries built without the opt-in assets.
func ReactAssets() (fs.FS, error) {
	return nil, errors.New("React Console is not embedded in this binary; build with make build-react")
}
