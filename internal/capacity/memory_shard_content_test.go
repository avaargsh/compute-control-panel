package capacity

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestShardedContentPins(t *testing.T) {
	for _, mode := range []string{"complete", "legacy", "partial", "invalid", "tampered", "wrong tensor", "extra byte"} {
		t.Run(mode, func(t *testing.T) {
			e, shards := shardInputs(shardIndex)
			for name, shard := range shards {
				raw := make([]byte, int(shard.Size))
				if _, err := shard.Reader.ReadAt(raw, 0); err != nil {
					t.Fatal(err)
				}
				shard.ContentSHA256 = fmt.Sprintf("%x", sha256.Sum256(raw))
				switch {
				case mode == "legacy" || mode == "partial" && name == "b.safetensors":
					shard.ContentSHA256 = ""
				case mode == "invalid" && name == "b.safetensors":
					shard.ContentSHA256 = strings.Repeat("G", 64)
				case mode == "tampered" && name == "b.safetensors":
					raw[len(raw)-1] ^= 1
				case mode == "wrong tensor" && name == "b.safetensors":
					raw, shard.HeaderSHA256 = testWeightFile(`{"c":{"dtype":"F16","shape":[],"data_offsets":[0,2]}}`, 2)
					shard.ContentSHA256 = fmt.Sprintf("%x", sha256.Sum256(raw))
				case mode == "extra byte" && name == "b.safetensors":
					raw = append(raw, 0)
				}
				shard.Reader = bytes.NewReader(raw)
				shards[name] = shard
			}
			got, err := VerifyShardedWeightInventoryV1([]byte(shardIndex), e, shards)
			if mode != "complete" && mode != "legacy" {
				if err == nil || got.Version != "" || got.Shards != nil {
					t.Fatalf("accepted: %+v %v", got, err)
				}
				return
			}
			want := "CONTENT_DIGEST_MATCH"
			if mode == "legacy" {
				want = "HEADER_ONLY"
			}
			if err != nil || got.EvidenceStatus != want || got.Parameters != 7 || got.PayloadBytes != 14 || len(got.Shards) != 2 {
				t.Fatalf("inventory: %+v %v", got, err)
			}
			for _, s := range got.Shards {
				if s.Inventory.EvidenceStatus != want || s.Inventory.ContentSHA256 != shards[s.Name].ContentSHA256 {
					t.Fatalf("shard: %+v", s)
				}
			}
		})
	}
}

type rejectShardRead struct{ t *testing.T }

func (r rejectShardRead) ReadAt([]byte, int64) (int, error) {
	r.t.Error("incomplete pins must be rejected before reading shards")
	return 0, io.EOF
}

func TestShardedContentPinsRejectPartialBeforeRead(t *testing.T) {
	e, shards := shardInputs(shardIndex)
	for name, shard := range shards {
		shard.Reader = rejectShardRead{t}
		if name == "a.safetensors" {
			shard.ContentSHA256 = strings.Repeat("a", 64)
		}
		shards[name] = shard
	}
	if _, err := VerifyShardedWeightInventoryV1([]byte(shardIndex), e, shards); err == nil {
		t.Fatal("accepted partial content pins")
	}
}
