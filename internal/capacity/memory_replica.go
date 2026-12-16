package capacity

// MemoryRankInput identifies a zero-based TP/PP coordinate in one replica.
// All ranks must describe the same model, runtime and workload configuration.
type MemoryRankInput struct {
	TPRank, PPRank uint64
	Input          MemoryEstimateInput
}

// ReplicaMemoryEstimate reports analytical rank requirements, not a verified
// physical placement. The maximum, not the average, is needed for a homogeneous
// device capacity comparison. TotalRequiredBytes is not a single-device budget.
type ReplicaMemoryEstimate struct {
	Version                                         string
	RankCount, MaxRequiredBytes, TotalRequiredBytes uint64
}

// EstimateReplicaMemoryV1 validates complete TP/PP coordinate coverage and
// necessary layer/parameter count consistency, then evaluates every rank.
// Counts alone cannot prove tensor identity or nonoverlapping pipeline layers;
// authenticated runtime configuration and per-rank tensor layout remain required.
func EstimateReplicaMemoryV1(ranks []MemoryRankInput) (ReplicaMemoryEstimate, error) {
	unknown := func() (ReplicaMemoryEstimate, error) { return ReplicaMemoryEstimate{}, ErrUnknownMemoryEstimate }
	if len(ranks) == 0 {
		return unknown()
	}
	base := ranks[0].Input
	count := uint64(len(ranks))
	if base.TP == 0 || base.PP == 0 || count%base.TP != 0 || count/base.TP != base.PP {
		return unknown()
	}
	// Only rank-local fields may differ; all model/workload assumptions match.
	common := func(in MemoryEstimateInput) MemoryEstimateInput {
		in.ResidentParameters, in.WeightOverheadBytes, in.LocalLayers, in.RuntimeOverheadBytes = 0, 0, 0, 0
		return in
	}
	identity := common(base)
	seen := make(map[[2]uint64]bool, len(ranks))
	stageLayers := make(map[uint64]uint64)
	remainingLayers, remainingWeights := base.Layers, base.TotalParameters
	out := ReplicaMemoryEstimate{Version: "ccp/memory-estimate/v1", RankCount: count}
	for _, rank := range ranks {
		in := rank.Input
		key := [2]uint64{rank.TPRank, rank.PPRank}
		if rank.TPRank >= base.TP || rank.PPRank >= base.PP || seen[key] || common(in) != identity {
			return unknown()
		}
		seen[key] = true
		estimate, err := EstimateMemoryV1(in)
		if err != nil || estimate.RequiredBytes > ^uint64(0)-out.TotalRequiredBytes {
			return unknown()
		}
		if layers, ok := stageLayers[rank.PPRank]; ok {
			if layers != in.LocalLayers {
				return unknown()
			}
		} else {
			if in.LocalLayers > remainingLayers {
				return unknown()
			}
			remainingLayers -= in.LocalLayers
			stageLayers[rank.PPRank] = in.LocalLayers
		}
		// Replicated parameters may legitimately make the rank sum larger than
		// the model total. This is a necessary lower bound, not identity proof.
		if in.ResidentParameters >= remainingWeights {
			remainingWeights = 0
		} else {
			remainingWeights -= in.ResidentParameters
		}
		out.TotalRequiredBytes += estimate.RequiredBytes
		if estimate.RequiredBytes > out.MaxRequiredBytes {
			out.MaxRequiredBytes = estimate.RequiredBytes
		}
	}
	if remainingLayers != 0 || remainingWeights != 0 {
		return unknown()
	}
	return out, nil
}
