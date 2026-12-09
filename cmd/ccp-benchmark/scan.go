package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"unicode/utf8"

	"github.com/avaargsh/compute-control-panel/internal/capacity/rawbenchmark"
)

const scanManifestMaxBytes = 1 << 20

type scanManifest struct {
	Version string                 `json:"version"`
	Limits  rawbenchmark.SLOLimits `json:"limits"`
	Points  []scanManifestPoint    `json:"points"`
}

type scanManifestPoint struct {
	NominalConcurrency uint64                   `json:"nominal_concurrency"`
	Raw                string                   `json:"raw"`
	Expected           rawbenchmark.Expectation `json:"expected"`
}

func readScanFile(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("scan input must be a bounded regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("scan input must be a bounded regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, errors.New("scan input exceeds byte budget")
	}
	return raw, nil
}

// runScan is descriptive only. The manifest's pins must come from an
// independent source; neither a matching digest nor nominal concurrency
// establishes authenticated deployment or capacity evidence.
func runScan(args []string, out, diagnostic io.Writer) error {
	flags := flag.NewFlagSet("ccp-benchmark scan", flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	var path string
	flags.StringVar(&path, "manifest", "", "ccp/slo-scan-manifest/v1 JSON; relative raw paths resolve beside the manifest")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if path == "" || flags.NArg() != 0 {
		return errors.New("-manifest is required; positional arguments are not supported")
	}
	raw, err := readScanFile(path, scanManifestMaxBytes)
	if err != nil {
		return err
	}
	if !utf8.Valid(raw) {
		return errors.New("invalid scan manifest encoding")
	}
	check := json.NewDecoder(bytes.NewReader(raw))
	check.UseNumber()
	if err := checkMemoryJSON(check, 0); err != nil {
		return fmt.Errorf("invalid scan manifest: %w", err)
	}
	if _, err := check.Token(); err != io.EOF {
		return errors.New("trailing scan manifest data")
	}
	var manifest scanManifest
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&manifest); err != nil {
		return err
	}
	if manifest.Version != "ccp/slo-scan-manifest/v1" || len(manifest.Points) == 0 || len(manifest.Points) > rawbenchmark.MaxScanPoints {
		return errors.New("invalid scan manifest version or point count")
	}
	remaining := int64(rawbenchmark.MaxScanBytes)
	points := make([]rawbenchmark.ScanPoint, 0, len(manifest.Points))
	for i, point := range manifest.Points {
		if point.Raw == "" {
			return fmt.Errorf("scan point %d: raw path is required", i+1)
		}
		artifact := point.Raw
		if !filepath.IsAbs(artifact) {
			artifact = filepath.Join(filepath.Dir(path), artifact)
		}
		limit := min(remaining, int64(rawbenchmark.MaxScanArtifactBytes))
		content, err := readScanFile(artifact, limit)
		if err != nil {
			return fmt.Errorf("scan point %d: %w", i+1, err)
		}
		remaining -= int64(len(content))
		points = append(points, rawbenchmark.ScanPoint{NominalConcurrency: point.NominalConcurrency, Expected: point.Expected, Raw: content})
	}
	report, err := rawbenchmark.VerifySLOScan(points, manifest.Limits)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(report)
}
