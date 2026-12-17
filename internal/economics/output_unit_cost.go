package economics

import (
	"errors"
	"math/big"
)

var errInvalidOutputTokenCost = errors.New("output token cost requires nonnegative cost and positive successful output count")

// outputTokenCostMinorUnits is arithmetic only. The caller must independently
// establish a complete, nonoverlapping, same-scope cost and output interval,
// currency metadata, and an authenticated exact successful output token count.
// A benchmark throughput rate is not a token count. The result is not a
// posting, evidence receipt, or financial finality decision. Retain exact
// fractions here; presentation rounding belongs to the consuming contract.
func outputTokenCostMinorUnits(cost *big.Int, successfulOutputTokens uint64) (unit, million *big.Rat, err error) {
	if cost == nil || cost.Sign() < 0 || successfulOutputTokens == 0 {
		return nil, nil, errInvalidOutputTokenCost
	}
	unit = new(big.Rat).SetFrac(new(big.Int).Set(cost), new(big.Int).SetUint64(successfulOutputTokens))
	million = new(big.Rat).Mul(unit, big.NewRat(1_000_000, 1))
	return unit, million, nil
}
