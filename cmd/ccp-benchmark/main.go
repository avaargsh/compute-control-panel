// ccp-benchmark produces a descriptive offline report for a pinned JSONL run.
// It does not contact a runtime, certify hardware, or authorize resources.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
	"github.com/avaargsh/compute-control-panel/internal/capacity/rawbenchmark"
)

type outputReport struct {
	Version        string                   `json:"version"`
	EvidenceStatus string                   `json:"evidence_status"`
	Expectation    rawbenchmark.Expectation `json:"expectation"`
	Report         rawbenchmark.Report      `json:"report"`
}

func run(args []string, out, diagnostic io.Writer) error {
	if len(args) > 0 && args[0] == "memory" {
		return runMemory(args[1:], out, diagnostic)
	}
	if len(args) > 0 && args[0] == "scan" {
		return runScan(args[1:], out, diagnostic)
	}
	if len(args) > 0 && args[0] == "calibrate" {
		return runCalibrate(args[1:], out, diagnostic)
	}
	var path string
	var showVersion bool
	var expected rawbenchmark.Expectation
	flags := flag.NewFlagSet("ccp-benchmark", flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	flags.BoolVar(&showVersion, "version", false, "print build identity and exit")
	flags.StringVar(&path, "raw", "", "path to original JSONL artifact")
	flags.StringVar(&expected.SHA256, "sha256", "", "independently supplied lowercase SHA-256")
	flags.StringVar(&expected.RunID, "run", "", "expected run ID")
	flags.StringVar(&expected.Scenario, "scenario", "", "expected workload scenario")
	flags.StringVar(&expected.ModelRevision, "model-revision", "", "expected model revision")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(diagnostic, "Use ccp-benchmark memory -help for analytical memory estimates; scan -help for nominal SLO reports; calibrate -help for sampled memory comparison.")
			return nil
		}
		return err
	}
	if showVersion {
		if len(args) != 1 || flags.NArg() != 0 || flags.NFlag() != 1 {
			return errors.New("-version must be used alone")
		}
		_, err := fmt.Fprintln(out, buildinfo.Line("ccp-benchmark"))
		return err
	}
	if flags.NArg() != 0 || path == "" || expected.SHA256 == "" || expected.RunID == "" || expected.Scenario == "" || expected.ModelRevision == "" {
		return errors.New("all five flags are required; positional arguments are not supported")
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("raw artifact must be a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	report, err := rawbenchmark.VerifyReportReader(file, expected)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(outputReport{Version: "ccp/benchmark-report/v1", EvidenceStatus: "UNATTESTED", Expectation: expected, Report: report})
}

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "ccp-benchmark:", err)
		os.Exit(1)
	}
}
