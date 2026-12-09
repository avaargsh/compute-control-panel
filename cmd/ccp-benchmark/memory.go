package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/avaargsh/compute-control-panel/internal/capacity"
)

func readMemoryFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > capacity.MaxHFConfigBytes {
		return nil, errors.New("memory input must be a regular file of at most 1 MiB")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, capacity.MaxHFConfigBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > capacity.MaxHFConfigBytes {
		return nil, errors.New("memory input exceeds 1 MiB")
	}
	return raw, nil
}

// Reject duplicate JSON fields (including case aliases accepted by Go structs)
// before decoding the caller's manifest. Limit nested depth and reject trailing data.
func checkMemoryJSON(d *json.Decoder, depth int) error {
	if depth > 16 {
		return errors.New("memory request nesting exceeds limit")
	}
	token, err := d.Token()
	if err != nil {
		return err
	}
	switch token {
	case json.Delim('{'):
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok {
				return errors.New("invalid memory request key")
			}
			name = strings.ToLower(name)
			if seen[name] {
				return errors.New("duplicate memory request key")
			}
			seen[name] = true
			if err = checkMemoryJSON(d, depth+1); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for d.More() {
			if err = checkMemoryJSON(d, depth+1); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = d.Token()
	return err
}

func runMemory(args []string, out, diagnostic io.Writer) error {
	flags := flag.NewFlagSet("ccp-benchmark memory", flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	var config, request, weights, weightsDigest, contentDigest string
	var index, indexDigest, shardPins, shardContentPins string
	var estimateSHA256 bool
	flags.StringVar(&config, "config", "", "pinned Hugging Face config.json")
	flags.StringVar(&request, "request", "", "HFMemoryRequest JSON with explicit rank residency and runtime evidence references")
	flags.StringVar(&weights, "weights", "", "optional unsharded unquantized Safetensors file")
	flags.StringVar(&weightsDigest, "weights-header-sha256", "", "independently supplied SHA-256 of exact Safetensors header bytes")
	flags.StringVar(&contentDigest, "weights-sha256", "", "optional independent SHA-256 of the entire single weights file (streams all bytes)")
	flags.StringVar(&index, "weights-index", "", "optional Hugging Face Safetensors index JSON")
	flags.StringVar(&indexDigest, "weights-index-sha256", "", "independently supplied index SHA-256")
	flags.StringVar(&shardPins, "weights-shard-pins", "", "JSON object mapping shard basenames to independently supplied header SHA-256")
	flags.StringVar(&shardContentPins, "weights-shard-content-pins", "", "optional JSON mapping every shard basename to independent full-file SHA-256 (streams all bytes)")
	flags.BoolVar(&estimateSHA256, "estimate-sha256", false, "print only the base estimate SHA-256 used by calibrate, after validating inputs")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || config == "" || request == "" {
		return errors.New("-config and -request are required")
	}
	// An explicitly requested verification must never silently fall back to
	// an unverified or header-only report when a caller supplies an empty pin.
	var emptyWeightFlag string
	flags.Visit(func(f *flag.Flag) {
		if (f.Name == "weights" || strings.HasPrefix(f.Name, "weights-")) && f.Value.String() == "" && emptyWeightFlag == "" {
			emptyWeightFlag = f.Name
		}
	})
	if emptyWeightFlag != "" {
		return fmt.Errorf("-%s must not be empty when supplied", emptyWeightFlag)
	}
	if (weights == "") != (weightsDigest == "") {
		return errors.New("-weights and -weights-header-sha256 must be supplied together")
	}
	if contentDigest != "" && weights == "" {
		return errors.New("-weights-sha256 requires single-file weights and header pin")
	}
	if index != "" || indexDigest != "" || shardPins != "" || shardContentPins != "" {
		if index == "" || indexDigest == "" || shardPins == "" || weights != "" {
			return errors.New("all three sharded weight flags are required and exclude single-file weights")
		}
	}
	raw, err := readMemoryFile(config)
	if err != nil {
		return err
	}
	manifest, err := readMemoryFile(request)
	if err != nil {
		return err
	}
	if !utf8.Valid(manifest) {
		return errors.New("invalid memory request encoding")
	}
	check := json.NewDecoder(bytes.NewReader(manifest))
	check.UseNumber()
	if err = checkMemoryJSON(check, 0); err != nil {
		return err
	}
	if _, err = check.Token(); err != io.EOF {
		return errors.New("trailing memory request data")
	}
	var req capacity.HFMemoryRequest
	d := json.NewDecoder(bytes.NewReader(manifest))
	d.DisallowUnknownFields()
	if err = d.Decode(&req); err != nil {
		return err
	}
	report, err := capacity.EstimateHFMemoryV1(raw, req)
	if err != nil {
		return err
	}
	if weights != "" {
		info, err := os.Stat(weights)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("weights must be a regular file")
		}
		f, err := os.Open(weights)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err = f.Stat()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("weights must be a regular file")
		}
		var inventory capacity.WeightInventory
		if contentDigest == "" {
			inventory, err = capacity.VerifyWeightInventoryV1(f, info.Size(), weightsDigest, req.WeightFormat, req.TotalParameters)
		} else {
			inventory, err = capacity.VerifyWeightContentV1(f, info.Size(), weightsDigest, contentDigest, req.WeightFormat, req.TotalParameters)
		}
		if err != nil {
			return err
		}
		report.WeightInventory = &inventory
	}
	if index != "" {
		inventory, err := readShardedWeights(index, indexDigest, shardPins, shardContentPins, req)
		if err != nil {
			return err
		}
		report.ShardedWeightInventory = &inventory
	}
	if estimateSHA256 {
		digest, err := capacity.HFMemoryEstimateSHA256V1(report)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, digest)
		return err
	}
	return json.NewEncoder(out).Encode(report)
}
