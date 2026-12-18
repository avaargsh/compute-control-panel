package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
)

func kubeEnv(key string) string {
	switch key {
	case "KUBERNETES_SERVICE_HOST":
		return "10.42.0.1"
	case "KUBERNETES_SERVICE_PORT_HTTPS":
		return "443"
	default:
		return ""
	}
}

func TestParseObservationOptionsRequiresUIDPinnedReadOnlyScope(t *testing.T) {
	opts, err := parseOptions([]string{
		"--tenant", "tenant-a", "--workload", "workload-a",
		"--generation", "7", "--namespace", "tenant-a",
		"--job", "job-a", "--uid", "job-uid-a",
	}, kubeEnv, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if opts.apiURL != "https://10.42.0.1:443" ||
		opts.kueueAPIVersion != "v1beta1" || opts.query.TenantID != "tenant-a" || opts.query.DesiredGeneration != 7 ||
		opts.query.ExpectedJobUID != "job-uid-a" ||
		!strings.HasSuffix(opts.tokenPath, "/serviceaccount/token") ||
		!strings.HasSuffix(opts.caPath, "/serviceaccount/ca.crt") {
		t.Fatalf("invalid observation target: %+v", opts)
	}
}

func TestParseObservationOptionsRejectsMissingIdentityAndInvalidClusterSettings(t *testing.T) {
	good := []string{
		"--tenant", "tenant-a", "--workload", "workload-a",
		"--generation", "7", "--namespace", "tenant-a",
		"--job", "job-a", "--uid", "job-uid-a",
	}
	cases := []struct {
		name string
		args []string
		env  func(string) string
	}{
		{"no target", nil, kubeEnv},
		{"UID omitted", good[:len(good)-2], kubeEnv},
		{"zero generation", append(append([]string{}, good...), "--generation", "0"), kubeEnv},
		{"invalid port", good, func(key string) string {
			if key == "KUBERNETES_SERVICE_PORT_HTTPS" {
				return "bad-port"
			}
			return kubeEnv(key)
		}},
		{"missing API host", good, func(key string) string {
			if key == "KUBERNETES_SERVICE_HOST" {
				return ""
			}
			return kubeEnv(key)
		}},
		{"unknown Kueue API", append(append([]string{}, good...), "--kueue-api-version", "v1beta3"), kubeEnv},
		{"unrecognized flag", append(append([]string{}, good...), "--delete-job"), kubeEnv},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseOptions(tc.args, tc.env, io.Discard); err == nil {
				t.Fatal("untrusted cluster or incomplete scope accepted")
			}
		})
	}
}

func TestParsePinnedKueueV1Beta2Candidate(t *testing.T) {
	opts, err := parseOptions([]string{
		"--tenant", "tenant-a", "--workload", "workload-a",
		"--generation", "7", "--namespace", "tenant-a",
		"--job", "job-a", "--uid", "job-uid-a",
		"--kueue-api-version", "v1beta2",
	}, kubeEnv, io.Discard)
	if err != nil || opts.kueueAPIVersion != "v1beta2" {
		t.Fatalf("candidate API pin=%q err=%v", opts.kueueAPIVersion, err)
	}
}

func TestVersionFlagSkipsKubernetesAccess(t *testing.T) {
	for _, args := range [][]string{{"-version"}, {"--version"}, {"-version=true"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var output bytes.Buffer
			err := run(context.Background(), args, func(key string) string {
				t.Fatalf("version must not read %s", key)
				return ""
			}, &output)
			if err != nil {
				t.Fatal(err)
			}
			if output.String() != buildinfo.Line("kueue-observe")+"\n" {
				t.Fatalf("output=%q", output.String())
			}
		})
	}
}

func TestVersionFlagRejectsExtraArguments(t *testing.T) {
	for _, args := range [][]string{
		{"-version", "extra"},
		{"--version", "extra"},
		{"-version=true", "extra"},
		{"-version", "-tenant", "t1"},
		{"--version", "--tenant", "t1"},
		{"-version=true", "-tenant", "t1"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var output bytes.Buffer
			err := run(context.Background(), args, func(key string) string {
				t.Fatalf("rejected version must not read %s", key)
				return ""
			}, &output)
			if err == nil || output.Len() != 0 || !strings.Contains(err.Error(), "-version must be used alone") {
				t.Fatalf("err=%v output=%q", err, output.String())
			}
		})
	}
}

func TestParseOptionsRejectsCombinedVersion(t *testing.T) {
	for _, args := range [][]string{
		{"-version", "extra"},
		{"--version", "extra"},
		{"-version=true", "extra"},
		{"-version", "-tenant", "t1"},
		{"-version=true", "-tenant", "t1"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var help bytes.Buffer
			_, err := parseOptions(args, kubeEnv, &help)
			if err == nil || errors.Is(err, errVersionRequested) || help.Len() != 0 || !strings.Contains(err.Error(), "-version must be used alone") {
				t.Fatalf("err=%v help=%q", err, help.String())
			}
		})
	}
}

func TestObserverHelpIsOffline(t *testing.T) {
	for _, arg := range []string{"-h", "--help"} {
		t.Run(arg, func(t *testing.T) {
			var output bytes.Buffer
			err := run(context.Background(), []string{arg}, func(key string) string {
				t.Fatalf("help must not read Kubernetes environment variable %q", key)
				return ""
			}, &output)
			if err != nil {
				t.Fatal(err)
			}
			for _, word := range []string{"Usage: kueue-observe", "read-only", "-tenant", "-workload", "-generation", "-namespace", "-job", "-uid", "-kueue-api-version", "KUBERNETES_SERVICE_HOST", "KUBERNETES_SERVICE_PORT_HTTPS"} {
				if !strings.Contains(output.String(), word) {
					t.Errorf("help missing %q", word)
				}
			}
		})
	}
}
