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

func TestVersionHelper(t *testing.T) {
	if os.Getenv("CCP_VERSION_HELPER") != "1" {
		return
	}
	args, ok := argsAfterDoubleDash()
	if !ok {
		os.Exit(2)
	}
	os.Args = append([]string{"host-anchor"}, args...)
	main()
	os.Exit(0)
}

func TestVersionFlagExitsBeforeConfiguration(t *testing.T) {
	for _, args := range [][]string{{"-version"}, {"--version"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			stdout, stderr, code := runCLI(t, args)
			want := buildinfo.Line("host-anchor") + "\n"
			if code != 0 || stdout != want || stderr != "" {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
		})
	}
}

func TestHostAnchorOfflineArgumentsMustStandAlone(t *testing.T) {
	cases := [][]string{
		{"--dry-run"},
		{"--dry-run", "--version"},
		{"--version", "--dry-run"},
		{"--help", "--version"},
		{"--version", "--extra"},
		{"--help", "-version"},
		{"-version", "-version"},
		{"--", "--version"},
		{"unexpected"},
	}
	envs := []struct {
		name  string
		extra []string
	}{
		{name: "env-absent"},
		{name: "env-present", extra: validLookingAnchorEnv()},
	}
	for _, env := range envs {
		for _, args := range cases {
			t.Run(env.name+"/"+strings.Join(args, " "), func(t *testing.T) {
				stdout, stderr, code := runCLI(t, args, env.extra...)
				if code != 2 || stdout != "" || !strings.Contains(stderr, "host-anchor does not accept arguments other than standalone help or version.") || !strings.Contains(stderr, "Usage: host-anchor") || strings.Contains(stderr, "invalid independent authority configuration") || strings.Contains(stderr, "independent authority process failed") {
					t.Fatalf("exit=%d stdout=%q stderr=%q; want argument rejection before configuration", code, stdout, stderr)
				}
			})
		}
	}
}

func TestHostAnchorHelpExitsBeforeConfiguration(t *testing.T) {
	required := []string{
		"CCP_HOST_ANCHOR_DATABASE_URL",
		"CCP_HOST_ANCHOR_CREDENTIAL_DIR",
		"CCP_HOST_ANCHOR_SCOPE",
		"CCP_HOST_ANCHOR_LISTEN_ADDR",
		"CCP_HOST_ANCHOR_HEALTH_ADDR",
	}
	for _, arg := range []string{"-h", "--help"} {
		t.Run(arg, func(t *testing.T) {
			stdout, stderr, code := runCLI(t, []string{arg})
			if code != 0 || stderr != "" || !strings.Contains(stdout, "Usage: host-anchor") || !strings.Contains(stdout, "--help") || !strings.Contains(stdout, "--version") || strings.Contains(stdout, "does not accept arguments") {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
			for _, name := range required {
				if !strings.Contains(stdout, name) {
					t.Fatalf("usage missing %s: stdout=%q", name, stdout)
				}
			}
		})
	}
}

func TestHostAnchorWithoutArgumentsRequiresConfiguration(t *testing.T) {
	stdout, stderr, code := runCLI(t, nil)
	if code != 2 || stdout != "" || strings.Contains(stdout, "(commit ") || !strings.Contains(stderr, "invalid independent authority configuration") || !strings.Contains(stderr, "all CCP_HOST_ANCHOR_* settings are required") || strings.Contains(stderr, "does not accept arguments") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func validLookingAnchorEnv() []string {
	return []string{
		"CCP_HOST_ANCHOR_DATABASE_URL=postgres://ccp_host_crl_publisher:secret@127.0.0.1:5432/postgres?sslmode=verify-full&sslrootcert=/etc/ccp/pg-ca.pem",
		"CCP_HOST_ANCHOR_CREDENTIAL_DIR=/etc/ccp/host-anchor",
		"CCP_HOST_ANCHOR_SCOPE=prod-host-crl",
		"CCP_HOST_ANCHOR_LISTEN_ADDR=0.0.0.0:9443",
		"CCP_HOST_ANCHOR_HEALTH_ADDR=127.0.0.1:9444",
	}
}

func runCLI(t *testing.T, args []string, extraEnv ...string) (stdout, stderr string, code int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestVersionHelper$", "--"}, args...)...)
	cmd.Env = helperEnv(extraEnv)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("timed out: stdout=%q stderr=%q err=%v", out.String(), errb.String(), err)
	}
	if err == nil {
		return out.String(), errb.String(), 0
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("run: %v stdout=%q stderr=%q", err, out.String(), errb.String())
	}
	return out.String(), errb.String(), exit.ExitCode()
}

func helperEnv(extra []string) []string {
	drop := map[string]struct{}{
		"CCP_HOST_ANCHOR_DATABASE_URL":   {},
		"CCP_HOST_ANCHOR_CREDENTIAL_DIR": {},
		"CCP_HOST_ANCHOR_SCOPE":          {},
		"CCP_HOST_ANCHOR_LISTEN_ADDR":    {},
		"CCP_HOST_ANCHOR_HEALTH_ADDR":    {},
		"CCP_VERSION_HELPER":             {},
	}
	env := []string{"CCP_VERSION_HELPER=1"}
	for _, entry := range os.Environ() {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if _, skip := drop[key]; skip {
			continue
		}
		env = append(env, entry)
	}
	return append(env, extra...)
}

func argsAfterDoubleDash() ([]string, bool) {
	for i, arg := range os.Args {
		if arg == "--" {
			return os.Args[i+1:], true
		}
	}
	return nil, false
}
