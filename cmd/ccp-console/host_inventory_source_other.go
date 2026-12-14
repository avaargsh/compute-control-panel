//go:build !linux

package main

import (
	"errors"
	"net/http"

	"github.com/avaargsh/compute-control-panel/internal/httpapi"
)

func newHostInventoryAPI(_ liveConfig, _ httpapi.ObservationReader, _ httpapi.GPUReferenceReader) (http.Handler, error) {
	return nil, errors.New("Host Inventory requires Linux")
}
