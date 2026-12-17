package economics

import (
	"math/big"
	"testing"
)

func TestOutputTokenCostExact(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		cost                  string
		tokens                uint64
		wantUnit, wantMillion string
	}{
		{"exact", "6600", 3000000, "11/5000", "2200"},
		{"fractional minor unit", "1", 3, "1/3", "1000000/3"},
		{"zero observed cost", "0", 1, "0", "0"},
		{"beyond uint64 cost", "18446744073709551616", 2, "9223372036854775808", "9223372036854775808000000"},
		{"large count", "1", 9007199254740993, "1/9007199254740993", "1000000/9007199254740993"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cost, ok := new(big.Int).SetString(tc.cost, 10)
			if !ok {
				t.Fatal("invalid fixture")
			}
			unit, million, err := outputTokenCostMinorUnits(cost, tc.tokens)
			if err != nil {
				t.Fatal(err)
			}
			if unit.RatString() != tc.wantUnit || million.RatString() != tc.wantMillion {
				t.Fatalf("got %s, %s; want %s, %s", unit.RatString(), million.RatString(), tc.wantUnit, tc.wantMillion)
			}
			if cost.String() != tc.cost {
				t.Fatal("caller cost changed")
			}
			unit.SetInt64(99)
			if million.RatString() != tc.wantMillion {
				t.Fatal("results share mutable state")
			}
		})
	}
}

func TestOutputTokenCostRejectsMissingDenominatorOrCost(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cost   *big.Int
		tokens uint64
	}{
		{"missing cost", nil, 1},
		{"negative cost", big.NewInt(-1), 1},
		{"no successful output", big.NewInt(1), 0},
		{"zero cost without output", big.NewInt(0), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unit, million, err := outputTokenCostMinorUnits(tc.cost, tc.tokens)
			if err == nil || unit != nil || million != nil {
				t.Fatalf("expected no ratio, got %v, %v, %v", unit, million, err)
			}
		})
	}
}
