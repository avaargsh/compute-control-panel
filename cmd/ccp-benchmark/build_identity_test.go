package main

import (
	"bytes"
	"errors"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
)

func TestStandaloneBuildIdentity(t *testing.T) {
	oldVersion, oldCommit, oldDate := buildinfo.Version, buildinfo.Commit, buildinfo.Date
	t.Cleanup(func() { buildinfo.Version, buildinfo.Commit, buildinfo.Date = oldVersion, oldCommit, oldDate })
	buildinfo.Version, buildinfo.Commit, buildinfo.Date = "test-preview", "local-test", "1970-01-01T00:00:00Z"
	for _, flag := range []string{"-version", "--version"} {
		t.Run(flag, func(t *testing.T) {
			var out, diagnostic bytes.Buffer
			err := run([]string{flag}, &out, &diagnostic)
			if err != nil || out.String() != "ccp-benchmark test-preview (commit local-test, built 1970-01-01T00:00:00Z)\n" || diagnostic.Len() != 0 {
				t.Fatalf("identity: %v stdout=%q stderr=%q", err, out.String(), diagnostic.String())
			}
		})
	}
	for _, args := range [][]string{{"--version", "extra"}, {"--", "--version"}, {"-raw", "--version"}, {"memory", "--version"}, {"scan", "--version"}, {"calibrate", "--version"}} {
		var out, diagnostic bytes.Buffer
		if err := run(args, &out, &diagnostic); err == nil || out.Len() != 0 {
			t.Fatalf("accepted non-standalone version: %v", args)
		}
	}
}

var errVersionOutput = errors.New("version output unavailable")

type failedVersionWriter struct{}

func (failedVersionWriter) Write([]byte) (int, error) { return 0, errVersionOutput }

func TestStandaloneBuildIdentityWriteError(t *testing.T) {
	var diagnostic bytes.Buffer
	if err := run([]string{"--version"}, failedVersionWriter{}, &diagnostic); !errors.Is(err, errVersionOutput) {
		t.Fatalf("expected output failure, got %v", err)
	}
}
