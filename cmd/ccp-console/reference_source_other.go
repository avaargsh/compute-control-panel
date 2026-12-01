//go:build !linux

package main

import (
	"errors"

	"github.com/avaargsh/compute-control-panel/internal/httpapi"
	"github.com/avaargsh/compute-control-panel/internal/kubeinventory"
)

func newReferenceReader(_ kubeinventory.Config, _ referenceConfig) (httpapi.GPUReferenceReader, error) {
	return nil, errors.New("GPU reference source requires Linux")
}
