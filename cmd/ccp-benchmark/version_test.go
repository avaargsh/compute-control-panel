package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
)

func TestBenchmarkVersion(t *testing.T) {
	for _, flag := range []string{"-version", "--version", "-version=true"} {
		t.Run(flag, func(t *testing.T) {
			var out, diagnostic bytes.Buffer
			err := run([]string{flag}, &out, &diagnostic)
			if err != nil || out.String() != buildinfo.Line("ccp-benchmark")+"\n" || diagnostic.Len() != 0 {
				t.Fatalf("version: err=%v stdout=%q stderr=%q", err, out.String(), diagnostic.String())
			}
		})
	}
}

func TestBenchmarkVersionDoesNotMaskInvalidCommand(t *testing.T) {
	for _, args := range [][]string{
		{}, {"-version=false"}, {"--", "--version"},
		{"-raw", "--version"}, {"--version", "extra"},
		{"--version", "-raw", "missing"}, {"memory", "--version"},
		{"scan", "--version"}, {"calibrate", "--version"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var out, diagnostic bytes.Buffer
			if err := run(args, &out, &diagnostic); err == nil || out.Len() != 0 {
				t.Fatalf("invalid command accepted: %v %q", err, out.String())
			}
		})
	}
}

func TestBenchmarkVersionHelpAndWriterFailure(t *testing.T) {
	var out, diagnostic bytes.Buffer
	if err := run([]string{"-help"}, &out, &diagnostic); err != nil || out.Len() != 0 || !strings.Contains(diagnostic.String(), "-version") {
		t.Fatalf("help: %v %q %q", err, out.String(), diagnostic.String())
	}
	if err := run([]string{"--version"}, rejectedVersionWriter{}, &diagnostic); !errors.Is(err, errVersionWrite) {
		t.Fatalf("write error not preserved: %v", err)
	}
}

var errVersionWrite = errors.New("version write failed")

type rejectedVersionWriter struct{}

func (rejectedVersionWriter) Write([]byte) (int, error) { return 0, errVersionWrite }
