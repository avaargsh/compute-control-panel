package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"
	"unicode/utf8"

	"github.com/avaargsh/compute-control-panel/internal/capacity"
)

func readCalibrationJSON(path string, dst any) error {
	raw, err := readScanFile(path, capacity.MaxHFConfigBytes)
	if err != nil {
		return err
	}
	if !utf8.Valid(raw) {
		return errors.New("invalid calibration input encoding")
	}
	check := json.NewDecoder(bytes.NewReader(raw))
	check.UseNumber()
	if err := checkMemoryJSON(check, 0); err != nil {
		return err
	}
	if _, err := check.Token(); err != io.EOF {
		return errors.New("trailing calibration input data")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(dst)
}

func runCalibrate(args []string, out, diagnostic io.Writer) error {
	flags := flag.NewFlagSet("ccp-benchmark calibrate", flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	var config, request, observation, asOfText string
	var source, windowStartText string
	var maxAge, maxGap time.Duration
	flags.StringVar(&config, "config", "", "pinned Hugging Face config.json")
	flags.StringVar(&request, "request", "", "original HFMemoryRequest JSON")
	flags.StringVar(&observation, "observation", "", "HFMemoryPeakObservation JSON; EstimateSHA256 from memory -estimate-sha256 (base report without optional weight inventories or trailing newline)")
	flags.StringVar(&asOfText, "as-of", "", "explicit evaluation timestamp (RFC3339)")
	flags.DurationVar(&maxAge, "max-age", 0, "maximum allowed observation age (e.g. 1h)")
	flags.StringVar(&source, "source", "", "optional pinned normalized sample JSONL")
	flags.StringVar(&windowStartText, "window-start", "", "declared start of sample coverage (RFC3339)")
	flags.DurationVar(&maxGap, "max-sample-gap", 0, "maximum gap including window boundaries")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(diagnostic, "Offline, UNATTESTED comparison only; not physical capacity or admission evidence.")
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || config == "" || request == "" || observation == "" || asOfText == "" || maxAge <= 0 {
		return errors.New("-config, -request, -observation, -as-of and positive -max-age are required")
	}
	asOf, err := time.Parse(time.RFC3339Nano, asOfText)
	if err != nil {
		return errors.New("invalid -as-of timestamp")
	}
	raw, err := readScanFile(config, capacity.MaxHFConfigBytes)
	if err != nil {
		return err
	}
	var req capacity.HFMemoryRequest
	if err := readCalibrationJSON(request, &req); err != nil {
		return fmt.Errorf("invalid calibration request: %w", err)
	}
	var obs capacity.HFMemoryPeakObservation
	if err := readCalibrationJSON(observation, &obs); err != nil {
		return fmt.Errorf("invalid peak observation: %w", err)
	}
	var report capacity.HFMemoryCalibrationReport
	sourceFlags := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "source" || f.Name == "window-start" || f.Name == "max-sample-gap" {
			sourceFlags = true
		}
	})
	if sourceFlags {
		if source == "" || windowStartText == "" || maxGap <= 0 {
			return errors.New("-source, -window-start and positive -max-sample-gap must be supplied together")
		}
		start, parseErr := time.Parse(time.RFC3339Nano, windowStartText)
		if parseErr != nil {
			return errors.New("invalid -window-start timestamp")
		}
		data, readErr := readScanFile(source, capacity.MaxHFMemorySampleSourceBytes)
		if readErr != nil {
			return readErr
		}
		report, err = capacity.CalibrateHFMemoryWithSourceV1(raw, req, obs, asOf, maxAge, data, start, maxGap)
	} else {
		report, err = capacity.CalibrateHFMemoryV1(raw, req, obs, asOf, maxAge)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(report)
}
