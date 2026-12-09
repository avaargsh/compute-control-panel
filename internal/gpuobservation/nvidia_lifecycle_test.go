package gpuobservation

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// Synthetic subprocess acceptance only: this does not certify hardware or
// establish that a missing UUID was physically removed or became allocatable.
func TestNVIDIAComparisonInventoryTransitions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	const replacement = "GPU-cccccccc-1234-1234-1234-123456789abc"
	dir := t.TempDir()
	probe, smi := filepath.Join(dir, "probe"), filepath.Join(dir, "smi")
	for _, path := range []string{probe, smi} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexec cat \"$0.csv\"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	rows := func(ids []string, native bool, usedMiB uint64) string {
		var out strings.Builder
		for _, id := range ids {
			if native {
				fmt.Fprintf(&out, "%s,68719476736,%d,N/A,N/A,N/A,N/A\n", id, usedMiB<<20)
			} else {
				fmt.Fprintf(&out, "%s,65536,%d\n", id, usedMiB)
			}
		}
		return out.String()
	}
	expected := []string{gpuA, gpuB}
	for _, tc := range []struct {
		name        string
		native, cli []string
		usedMiB     uint64
		failure     FailureStage
	}{
		{"initial", expected, expected, 0, ""},
		{"smi_missing", expected, []string{gpuA}, 1, FailureMismatch},
		{"nvml_missing", []string{gpuA}, expected, 2, FailureMismatch},
		{"both_missing", []string{gpuA}, []string{gpuA}, 3, FailureMismatch},
		{"both_replaced", []string{gpuA, replacement}, []string{gpuA, replacement}, 4, FailureMismatch},
		{"unexpected_extra", []string{gpuA, gpuB, replacement}, []string{gpuA, gpuB, replacement}, 5, FailureMismatch},
		{"duplicate_smi", expected, []string{gpuA, gpuA}, 6, FailureSMI},
		{"all_missing", nil, nil, 7, FailureNVML},
		{"restored_reordered", []string{gpuB, gpuA}, []string{gpuB, gpuA}, 8, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, f := range []struct{ path, data string }{
				{probe + ".csv", rows(tc.native, true, tc.usedMiB)},
				{smi + ".csv", rows(tc.cli, false, tc.usedMiB)},
			} {
				if err := os.WriteFile(f.path, []byte(f.data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := CollectNVIDIAComparison(context.Background(), probe, smi, expected)
			if tc.failure != "" {
				code, _ := PublicFailure(err)
				if err == nil || code != string(tc.failure) || !reflect.DeepEqual(got, NVIDIAComparison{}) {
					t.Fatalf("inconsistent inventory published: got=%+v err=%v code=%s want=%s", got, err, code, tc.failure)
				}
				return
			}
			if err != nil || len(got.NVML.Devices) != 2 || len(got.SMI.Devices) != 2 || got.NVML.StartedAt.IsZero() || got.SMI.StartedAt.Before(got.NVML.FinishedAt) {
				t.Fatalf("valid inventory rejected: got=%+v err=%v", got, err)
			}
			for i, id := range expected {
				if got.NVML.Devices[i].UUID != id || got.SMI.Devices[i].UUID != id || got.NVML.Devices[i].UsedBytes != tc.usedMiB<<20 || got.SMI.Devices[i].UsedMiB != tc.usedMiB {
					t.Fatalf("stale or changed recovery observation: got=%+v", got)
				}
			}
		})
	}
	if !reflect.DeepEqual(expected, []string{gpuA, gpuB}) {
		t.Fatal("expected inventory was mutated")
	}
}
