//go:build !linux

package main

import (
	"context"
	"errors"
	"io"
)

func runScopedNodeGPUObservation(_ context.Context, _ io.Writer) error {
	return errors.New("scoped Node GPU observation requires Linux")
}
