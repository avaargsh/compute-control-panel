package capacity

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestWeightContentDigest(t *testing.T) {
	raw, header := testWeightFile(`{"a":{"dtype":"F16","shape":[2],"data_offsets":[0,4]}}`, 4)
	pin := fmt.Sprintf("%x", sha256.Sum256(raw))
	got, err := VerifyWeightContentV1(bytes.NewReader(raw), int64(len(raw)), header, pin, "fp16", 2)
	if err != nil || got.EvidenceStatus != "CONTENT_DIGEST_MATCH" || got.ContentSHA256 != pin || got.HeaderSHA256 != header || got.Parameters != 2 {
		t.Fatalf("content: %+v %v", got, err)
	}
	legacy, err := VerifyWeightInventoryV1(bytes.NewReader(raw), int64(len(raw)), header, "fp16", 2)
	if err != nil || legacy.EvidenceStatus != "HEADER_ONLY" || legacy.ContentSHA256 != "" {
		t.Fatalf("legacy: %+v %v", legacy, err)
	}
	tampered := append([]byte(nil), raw...)
	tampered[len(tampered)-1] ^= 1
	if _, err := VerifyWeightInventoryV1(bytes.NewReader(tampered), int64(len(tampered)), header, "fp16", 2); err != nil {
		t.Fatalf("header-only changed behavior: %v", err)
	}
	for _, tc := range []struct {
		name        string
		raw         []byte
		size        int64
		header, pin string
		count       uint64
	}{
		{"payload tampered", tampered, int64(len(raw)), header, pin, 2},
		{"truncated", raw[:len(raw)-1], int64(len(raw)), header, pin, 2},
		{"extra byte", append(append([]byte(nil), raw...), 0), int64(len(raw)), header, pin, 2},
		{"wrong header", raw, int64(len(raw)), strings.Repeat("0", 64), pin, 2},
		{"wrong count", raw, int64(len(raw)), header, pin, 3},
		{"invalid pin", raw, int64(len(raw)), header, strings.Repeat("G", 64), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := VerifyWeightContentV1(bytes.NewReader(tc.raw), tc.size, tc.header, tc.pin, "fp16", tc.count); err == nil || got != (WeightInventory{}) {
				t.Fatalf("accepted: %+v %v", got, err)
			}
		})
	}
}
