package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
)

func TestConsoleRejectsPositionalArgumentsBeforeConfig(t *testing.T) {
	for _, args := range [][]string{
		{"install"},
		{"-check-config", "unexpected"},
		{"-check-node-source", "unexpected"},
		{"unexpected", "-check-config"},
		{"--", "unexpected"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestConsoleArgumentHelper$", "--"}, args...)...)
			cmd.Env = append(os.Environ(), "CCP_CONSOLE_ARGUMENT_HELPER=1")
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			var exit *exec.ExitError
			err := cmd.Run()
			if !errors.As(err, &exit) || exit.ExitCode() != 2 || stdout.Len() != 0 ||
				!strings.Contains(stderr.String(), "console does not accept positional arguments") {
				t.Fatalf("err=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
			}
		})
	}
}

func TestConsoleArgumentHelper(t *testing.T) {
	if os.Getenv("CCP_CONSOLE_ARGUMENT_HELPER") != "1" {
		return
	}
	// main parses package-level flags; replace the test harness arguments.
	os.Args = append([]string{"ccp-console"}, os.Args[3:]...)
	main()
	os.Exit(0)
}

func TestConsoleStandaloneVersion(t *testing.T) {
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"-version"}, 0},
		{[]string{"--version"}, 0},
		{[]string{"--version", "-check-config"}, 2},
		{[]string{"--version", "-check-node-source"}, 2},
		{[]string{"--version=false"}, 2},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestConsoleArgumentHelper$", "--"}, tc.args...)...)
			cmd.Env = append(os.Environ(), "CCP_CONSOLE_ARGUMENT_HELPER=1")
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if tc.code == 0 {
				if err != nil || stdout.String() != buildinfo.Line("ccp-console")+"\n" || stderr.Len() != 0 {
					t.Fatalf("err=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
				}
				return
			}
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != tc.code || stdout.Len() != 0 ||
				!strings.Contains(stderr.String(), "standalone -version or --version") {
				t.Fatalf("err=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
			}
		})
	}
}

func TestConsoleRejectsMixedPreflightModesBeforeConfig(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestConsoleArgumentHelper$", "--", "-check-config", "-check-node-source")
	cmd.Env = append(os.Environ(), "CCP_CONSOLE_ARGUMENT_HELPER=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	var exit *exec.ExitError
	err := cmd.Run()
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || stdout.Len() != 0 ||
		!strings.Contains(stderr.String(), "mutually exclusive") {
		t.Fatalf("err=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
}

func TestConsoleRejectsMixedReactModesBeforeConfig(t *testing.T) {
	for _, other := range []string{"-ui-enable"} {
		t.Run(other, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestConsoleArgumentHelper$", "--", "-ui-react", other)
			cmd.Env = append(os.Environ(), "CCP_CONSOLE_ARGUMENT_HELPER=1")
			output, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 2 ||
				!strings.Contains(string(output), "console -ui-react is mutually exclusive") {
				t.Fatalf("err=%v output=%q", err, output)
			}
		})
	}
}

// An explicit reference request still fails closed without a configured
// verifier and scope; permitting the flag combination is not authorization.
func TestConsoleReactReferenceRequiresConfiguration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestConsoleArgumentHelper$", "--", "-ui-react", "-gpu-reference-enable", "-check-config")
	cmd.Env = append(os.Environ(), "CCP_CONSOLE_ARGUMENT_HELPER=1")
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(output), "console bcrypt verifier unavailable") {
		t.Fatalf("err=%v output=%q", err, output)
	}
}
