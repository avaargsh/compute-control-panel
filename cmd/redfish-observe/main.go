// redfish-observe reads one BMC-reported chassis or CDU observation.
// It does not establish hardware identity, health, or scheduling eligibility.
package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
	"github.com/avaargsh/compute-control-panel/internal/observation"
)

func readFileBounded(name string, limit int64) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, observation.ErrSourceCredentials
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, observation.ErrSourceCredentials
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(b)) > limit || len(b) == 0 {
		return nil, observation.ErrSourceCredentials
	}
	return b, nil
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if buildinfo.VersionRequested(args) {
		if len(args) != 1 {
			return errors.New("-version must be used alone")
		}
		fmt.Fprintln(out, buildinfo.Line("redfish-observe"))
		return nil
	}
	var cfg observation.RedfishConfig
	var caFile, passwordFile, cduID, format string
	f := flag.NewFlagSet("redfish-observe", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&cfg.Endpoint, "endpoint", "", "BMC HTTPS origin")
	f.StringVar(&cfg.ChassisID, "chassis", "", "configured Redfish chassis ID (exclusive with -cdu)")
	f.StringVar(&cduID, "cdu", "", "configured Redfish cooling distribution unit ID (exclusive with -chassis)")
	f.StringVar(&cfg.SourceID, "source", "", "configured BMC source ID (not a host identity)")
	f.StringVar(&caFile, "ca", "", "trusted BMC CA PEM file")
	f.StringVar(&cfg.Username, "username", "", "read-only BMC username")
	f.StringVar(&passwordFile, "password-file", "", "BMC password file, not a command-line secret")
	f.StringVar(&format, "format", "json", "output format: json, or prometheus (CDU only)")
	f.DurationVar(&cfg.TTL, "ttl", 30*time.Second, "maximum collection age (not sensor age)")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(out, "Usage: redfish-observe [flags] (read-only; all identity and credential flags required)")
			f.SetOutput(out)
			f.PrintDefaults()
			return nil
		}
		return errors.New("invalid redfish-observe flags")
	}
	if f.NArg() != 0 || cfg.Endpoint == "" || (cfg.ChassisID == "") == (cduID == "") || cfg.SourceID == "" || caFile == "" || cfg.Username == "" || passwordFile == "" || cfg.TTL <= 0 {
		return errors.New("exactly one of -chassis or -cdu and all identity and credential flags are required")
	}
	if format != "json" && (format != "prometheus" || cduID == "") {
		return errors.New("unsupported output format; prometheus requires -cdu")
	}
	ca, err := readFileBounded(caFile, 1<<20)
	if err != nil {
		return err
	}
	cfg.Roots = x509.NewCertPool()
	if !cfg.Roots.AppendCertsFromPEM(ca) {
		return observation.ErrSourceCredentials
	}
	password, err := readFileBounded(passwordFile, 4096)
	if err != nil {
		return err
	}
	cfg.Password = strings.TrimSuffix(strings.TrimSuffix(string(password), "\n"), "\r")
	if cduID != "" {
		r, err := observation.NewCDURedfishReader(observation.CDURedfishConfig{Endpoint: cfg.Endpoint, CDUID: cduID, SourceID: cfg.SourceID, Roots: cfg.Roots, Username: cfg.Username, Password: cfg.Password, TTL: cfg.TTL})
		if err != nil {
			return err
		}
		snapshot, err := r.Collect(ctx)
		if err != nil {
			return err
		}
		if format == "prometheus" {
			frame, err := observation.RenderCDUMetrics(snapshot, time.Now().UTC())
			if err != nil {
				return err
			}
			n, err := out.Write(frame)
			if err == nil && n != len(frame) {
				return io.ErrShortWrite
			}
			return err
		}
		return json.NewEncoder(out).Encode(snapshot)
	}
	r, err := observation.NewRedfishReader(cfg)
	if err != nil {
		return err
	}
	snapshot, err := r.Collect(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(snapshot)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "redfish-observe: read-only observation failed:", err)
		os.Exit(1)
	}
}
