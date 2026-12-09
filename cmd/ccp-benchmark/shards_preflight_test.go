package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/capacity"
)

func TestShardedWeightsPreflight(t *testing.T) {
	dir := t.TempDir()
	index := []byte(`{"metadata":{"total_size":2},"weight_map":{"a":"a.safetensors"}}`)
	indexPath := filepath.Join(dir, "index.json")
	pinPath := filepath.Join(dir, "pins.json")
	if err := os.WriteFile(indexPath, index, 0600); err != nil {
		t.Fatal(err)
	}
	indexDigest := fmt.Sprintf("%x", sha256.Sum256(index))
	req := capacity.HFMemoryRequest{ModelRevision: strings.Repeat("a", 40), WeightFormat: "fp16", TotalParameters: 1}
	got, err := readShardedWeights(indexPath, strings.Repeat("0", 64), pinPath, "", req)
	if err == nil || !strings.Contains(err.Error(), "index digest mismatch") || got.Version != "" || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected index rejection before pin read: %+v %v", got, err)
	}
	writePin := func(digest string) {
		t.Helper()
		raw, err := json.Marshal(map[string]string{"a.safetensors": digest})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pinPath, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, digest := range []string{strings.Repeat("G", 64), strings.Repeat("A", 64)} {
		writePin(digest)
		got, err := readShardedWeights(indexPath, indexDigest, pinPath, "", req)
		if err == nil || !strings.Contains(err.Error(), "invalid shard basename or header pin") || got.Version != "" || errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected invalid pin before shard open: %+v %v", got, err)
		}
	}
	header := []byte(`{"a":{"dtype":"F16","shape":[1],"data_offsets":[0,2]}}`)
	writePin(fmt.Sprintf("%x", sha256.Sum256(header)))
	if _, err := readShardedWeights(indexPath, indexDigest, pinPath, "", req); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("valid pins should reach missing shard: %v", err)
	}
	raw := make([]byte, 8+len(header)+2)
	binary.LittleEndian.PutUint64(raw, uint64(len(header)))
	copy(raw[8:], header)
	if err := os.WriteFile(filepath.Join(dir, "a.safetensors"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	got, err = readShardedWeights(indexPath, indexDigest, pinPath, "", req)
	if err != nil || got.EvidenceStatus != "HEADER_ONLY" || got.Parameters != 1 || got.PayloadBytes != 2 || len(got.Shards) != 1 {
		t.Fatalf("valid inventory: %+v %v", got, err)
	}
}
