// kueue-observe performs a one-shot, read-only observation of a known,
// UID-pinned Kubernetes Job from inside a Pod with mounted ServiceAccount files.
// It never creates, patches, deletes or schedules Kubernetes resources.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

var errVersionRequested = errors.New("version requested")

const serviceAccountPath = "/var/run/secrets/kubernetes.io/serviceaccount"

type observationOptions struct {
	apiURL          string
	caPath          string
	tokenPath       string
	kueueAPIVersion string
	query           provider.KubernetesJobQuery
}

func parseOptions(args []string, getenv func(string) string, help io.Writer) (observationOptions, error) {
	var opts observationOptions
	flags := flag.NewFlagSet("kueue-observe", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&opts.query.TenantID, "tenant", "", "expected CCP tenant ID")
	flags.StringVar(&opts.query.WorkloadID, "workload", "", "expected CCP Workload ID")
	flags.Uint64Var(&opts.query.DesiredGeneration, "generation", 0, "expected desired generation")
	flags.StringVar(&opts.query.Namespace, "namespace", "", "authorized Kubernetes namespace")
	flags.StringVar(&opts.query.JobName, "job", "", "existing Kubernetes Job name")
	flags.StringVar(&opts.query.ExpectedJobUID, "uid", "", "immutable expected Kubernetes Job UID")
	flags.StringVar(&opts.caPath, "ca", serviceAccountPath+"/ca.crt", "mounted Kubernetes API CA path")
	flags.StringVar(&opts.tokenPath, "token", serviceAccountPath+"/token", "mounted ServiceAccount token path")
	flags.StringVar(&opts.kueueAPIVersion, "kueue-api-version", provider.KueueAPIV1Beta1, "pinned Kueue API version (v1beta2 is read-only candidate)")
	var showVersion bool
	flags.BoolVar(&showVersion, "version", false, "print version and exit")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(help, "Usage: kueue-observe [flags]")
			fmt.Fprintln(help, "Inspect an existing, UID-pinned Kubernetes Job (read-only).")
			fmt.Fprintln(help, "Set KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT_HTTPS when running an observation.")
			flags.SetOutput(help)
			flags.PrintDefaults()
		}
		return observationOptions{}, err
	}
	if showVersion {
		if len(args) != 1 || flags.NArg() != 0 || flags.NFlag() != 1 {
			return observationOptions{}, errors.New("-version must be used alone")
		}
		fmt.Fprintln(help, buildinfo.Line("kueue-observe"))
		return observationOptions{}, errVersionRequested
	}
	if len(flags.Args()) != 0 || getenv == nil {
		return observationOptions{}, errors.New("unexpected arguments or absent environment")
	}
	for _, s := range []string{
		opts.query.TenantID, opts.query.WorkloadID, opts.query.Namespace,
		opts.query.JobName, opts.query.ExpectedJobUID, opts.caPath, opts.tokenPath,
	} {
		if s == "" || s != strings.TrimSpace(s) {
			return observationOptions{}, errors.New("all Job identity and credential-path flags are required")
		}
	}
	if opts.query.DesiredGeneration == 0 {
		return observationOptions{}, errors.New("desired generation must be positive")
	}
	if opts.kueueAPIVersion != provider.KueueAPIV1Beta1 && opts.kueueAPIVersion != provider.KueueAPIV1Beta2 {
		return observationOptions{}, errors.New("unsupported pinned Kueue API version")
	}
	host := getenv("KUBERNETES_SERVICE_HOST")
	port := getenv("KUBERNETES_SERVICE_PORT_HTTPS")
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 || host == "" ||
		host != strings.TrimSpace(host) || strings.ContainsAny(host, "/?@#\\") {
		return observationOptions{}, errors.New("invalid Kubernetes API service host or HTTPS port")
	}
	opts.apiURL = "https://" + net.JoinHostPort(host, port)
	return opts, nil
}

func run(ctx context.Context, args []string, getenv func(string) string, out io.Writer) error {
	if buildinfo.VersionRequested(args) {
		if len(args) != 1 {
			return errors.New("-version must be used alone")
		}
		fmt.Fprintln(out, buildinfo.Line("kueue-observe"))
		return nil
	}
	opts, err := parseOptions(args, getenv, out)
	if errors.Is(err, flag.ErrHelp) || errors.Is(err, errVersionRequested) {
		return nil
	}
	if err != nil {
		return err
	}
	reader, err := provider.NewServiceAccountKueueObservationCollectorForVersion(
		opts.apiURL, opts.caPath, opts.tokenPath, opts.kueueAPIVersion,
	)
	if err != nil {
		return err
	}
	observeCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	collected, err := reader.Collect(observeCtx, opts.query)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(collected)
}

func main() {
	if args := os.Args[1:]; len(args) == 1 && buildinfo.VersionRequested(args) {
		fmt.Println(buildinfo.Line("kueue-observe"))
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Getenv, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "kueue-observe: read-only observation failed:", err)
		os.Exit(1)
	}
}
