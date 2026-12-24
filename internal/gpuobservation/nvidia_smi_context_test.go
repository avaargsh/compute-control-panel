package gpuobservation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNvidiaSMIContextOutcome(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{
		{"deadline", context.DeadlineExceeded},
		{"cancel_during_collection", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Synthetic executable fixture; no vendor or hardware claim.
			dir := t.TempDir()
			path := filepath.Join(dir, "nvidia-smi")
			if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s\\n' '"+gpuA+", 65536, 0'\ntouch \"${0%/*}/ready\"\nexec sleep 10\n"), 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.want == context.DeadlineExceeded {
				var deadlineCancel context.CancelFunc
				ctx, deadlineCancel = context.WithTimeout(ctx, 200*time.Millisecond)
				defer deadlineCancel()
			} else {
				// Cancel only after the child started and emitted a valid row.
				done := make(chan struct{})
				defer close(done)
				go func() {
					ticker := time.NewTicker(5 * time.Millisecond)
					defer ticker.Stop()
					for {
						select {
						case <-done:
							return
						case <-ticker.C:
							if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
								cancel()
								return
							}
						}
					}
				}()
			}
			got, err := CollectNvidiaSMI(ctx, path)
			if !errors.Is(err, tc.want) || len(got.Devices) != 0 || !got.StartedAt.IsZero() || !got.FinishedAt.IsZero() {
				t.Fatalf("context outcome lost or partial snapshot returned: got=%+v err=%v want=%v", got, err, tc.want)
			}
		})
	}
}
