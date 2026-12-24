package capacity

import "testing"

func replicaInputs() []MemoryRankInput {
	base := memoryInput()
	base.TotalParameters = 1000
	out := make([]MemoryRankInput, 0, 4)
	for pp := uint64(0); pp < 2; pp++ {
		for tp := uint64(0); tp < 2; tp++ {
			in := base
			in.ResidentParameters = 250
			if pp == 1 {
				in.RuntimeOverheadBytes = 200
			}
			out = append(out, MemoryRankInput{TPRank: tp, PPRank: pp, Input: in})
		}
	}
	return out
}

func TestMemoryReplicaUsesMaximumRank(t *testing.T) {
	inputs := replicaInputs()
	got, err := EstimateReplicaMemoryV1(inputs)
	if err != nil || got.RankCount != 4 || got.MaxRequiredBytes != 1334 || got.TotalRequiredBytes != 5116 {
		t.Fatalf("replica estimate: %+v, %v", got, err)
	}
	inputs[0], inputs[3] = inputs[3], inputs[0]
	reordered, err := EstimateReplicaMemoryV1(inputs)
	if err != nil || reordered != got {
		t.Fatalf("rank order changed result: %+v, %v", reordered, err)
	}
}

func TestMemoryReplicaRejectsIncompleteOrInconsistentRanks(t *testing.T) {
	for name, mutate := range map[string]func([]MemoryRankInput) []MemoryRankInput{
		"missing rank":              func(r []MemoryRankInput) []MemoryRankInput { return r[:3] },
		"duplicate rank":            func(r []MemoryRankInput) []MemoryRankInput { r[3] = r[0]; return r },
		"out of range":              func(r []MemoryRankInput) []MemoryRankInput { r[3].TPRank = 2; return r },
		"inconsistent stage layers": func(r []MemoryRankInput) []MemoryRankInput { r[0].Input.LocalLayers = 1; return r },
		"missing layers": func(r []MemoryRankInput) []MemoryRankInput {
			r[0].Input.LocalLayers = 1
			r[1].Input.LocalLayers = 1
			return r
		},
		"missing weights":       func(r []MemoryRankInput) []MemoryRankInput { r[0].Input.ResidentParameters--; return r },
		"revision mismatch":     func(r []MemoryRankInput) []MemoryRankInput { r[0].Input.ModelRevision = "other"; return r },
		"runtime mismatch":      func(r []MemoryRankInput) []MemoryRankInput { r[0].Input.Runtime = "sglang"; return r },
		"context mismatch":      func(r []MemoryRankInput) []MemoryRankInput { r[0].Input.ContextTokens++; return r },
		"rank estimate invalid": func(r []MemoryRankInput) []MemoryRankInput { r[0].Input.RuntimeOverheadBytes = 0; return r },
		"total overflow": func(r []MemoryRankInput) []MemoryRankInput {
			for i := range r {
				r[i].Input.RuntimeOverheadBytes = 1 << 62
			}
			return r
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := EstimateReplicaMemoryV1(mutate(replicaInputs())); err == nil || got != (ReplicaMemoryEstimate{}) {
				t.Fatalf("accepted: %+v, %v", got, err)
			}
		})
	}
	if got, err := EstimateReplicaMemoryV1(nil); err == nil || got != (ReplicaMemoryEstimate{}) {
		t.Fatalf("empty set accepted: %+v, %v", got, err)
	}
}
