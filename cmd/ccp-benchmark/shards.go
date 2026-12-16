package main

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/avaargsh/compute-control-panel/internal/capacity"
)

// readShardedWeights opens only explicitly pinned local shards beside the
// index. The capacity verifier owns tensor parsing and ownership checks.
func readShardedWeights(indexPath, indexDigest, pinPath, contentPinPath string, req capacity.HFMemoryRequest) (capacity.ShardedWeightInventory, error) {
	fail := func(err error) (capacity.ShardedWeightInventory, error) {
		return capacity.ShardedWeightInventory{}, err
	}
	index, err := readScanFile(indexPath, capacity.MaxHFConfigBytes)
	if err != nil {
		return fail(err)
	}
	if !capacity.ValidWeightIndexDigest(index, indexDigest) {
		return fail(errors.New("weight index digest mismatch"))
	}
	var pins map[string]string
	if err := readCalibrationJSON(pinPath, &pins); err != nil {
		return fail(err)
	}
	if len(pins) == 0 || len(pins) > capacity.MaxWeightShards {
		return fail(errors.New("invalid shard pin count"))
	}
	for name, digest := range pins {
		if !capacity.ValidWeightShardPin(name, digest) {
			return fail(errors.New("invalid shard basename or header pin"))
		}
	}
	var contentPins map[string]string
	if contentPinPath != "" {
		if err := readCalibrationJSON(contentPinPath, &contentPins); err != nil {
			return fail(err)
		}
		if len(contentPins) != len(pins) {
			return fail(errors.New("content pins must cover exactly the header pin set"))
		}
		for name := range pins {
			if !capacity.ValidWeightShardPin(name, contentPins[name]) {
				return fail(errors.New("missing or invalid shard content pin"))
			}
		}
	}
	shards := make(map[string]capacity.WeightShard, len(pins))
	for name, digest := range pins {
		path := filepath.Join(filepath.Dir(indexPath), name)
		info, err := os.Stat(path)
		if err != nil {
			return fail(err)
		}
		if !info.Mode().IsRegular() {
			return fail(errors.New("shard must be a regular file"))
		}
		f, err := os.Open(path)
		if err != nil {
			return fail(err)
		}
		defer f.Close()
		info, err = f.Stat()
		if err != nil {
			return fail(err)
		}
		if !info.Mode().IsRegular() {
			return fail(errors.New("shard must be a regular file"))
		}
		shards[name] = capacity.WeightShard{Reader: f, Size: info.Size(), HeaderSHA256: digest, ContentSHA256: contentPins[name]}
	}
	return capacity.VerifyShardedWeightInventoryV1(index, capacity.ShardedWeightExpectation{ModelRevision: req.ModelRevision, IndexSHA256: indexDigest, WeightFormat: req.WeightFormat, TotalParameters: req.TotalParameters}, shards)
}
