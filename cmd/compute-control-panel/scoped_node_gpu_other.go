//go:build !linux

package main

import (
	"context"
	"errors"
	"io"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

func runScopedNodeGPUObservation(_ context.Context, _ io.Writer, _ bool) error {
	return gpuobservation.MarkFailure(gpuobservation.FailurePlatform, errors.New("scoped Node GPU observation requires Linux"))
}
