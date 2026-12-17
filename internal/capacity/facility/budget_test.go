package facility

import (
	"errors"
	"math"
	"testing"
)

func watts(v int64) *int64 { return &v }

func rackBudget() BudgetSnapshot {
	return BudgetSnapshot{
		Domain:             Domain{ID: "rack-03-circuit-a", Kind: Power},
		Revision:           12,
		RatedWatts:         120_000,
		QualifiedWatts:     110_000,
		OperationalWatts:   100_000,
		SafetyMarginWatts:  10_000,
		UnmanagedWatts:     watts(20_000),
		ReservedWatts:      15_000,
		CommittedWatts:     40_000,
		ActualManagedWatts: watts(22_000),
	}
}

func TestEvaluateBudget(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*BudgetSnapshot)
		want Budget
	}{
		{"rack example", func(*BudgetSnapshot) {}, Budget{AvailableWatts: 15_000, ActualKnown: true}},
		{"reserve more", func(s *BudgetSnapshot) { s.ReservedWatts += 10_000 }, Budget{AvailableWatts: 5_000, ActualKnown: true}},
		{"reservation becomes commitment", func(s *BudgetSnapshot) { s.ReservedWatts -= 10_000; s.CommittedWatts += 10_000 }, Budget{AvailableWatts: 15_000, ActualKnown: true}},
		{"idle committed workload", func(s *BudgetSnapshot) { s.ActualManagedWatts = watts(0) }, Budget{AvailableWatts: 15_000, ActualKnown: true}},
		{"actual overage is separate", func(s *BudgetSnapshot) { s.ActualManagedWatts = watts(45_000) }, Budget{AvailableWatts: 15_000, ActualKnown: true, ActualOverageWatts: 5_000}},
		{"unknown actual is explicit", func(s *BudgetSnapshot) { s.ActualManagedWatts = nil }, Budget{AvailableWatts: 15_000}},
		{"known zero unmanaged", func(s *BudgetSnapshot) { s.UnmanagedWatts = watts(0) }, Budget{AvailableWatts: 35_000, ActualKnown: true}},
		{"exact fit", func(s *BudgetSnapshot) { s.OperationalWatts = 85_000 }, Budget{ActualKnown: true}},
		{"derated capacity", func(s *BudgetSnapshot) { s.OperationalWatts = 75_000 }, Budget{DeficitWatts: 10_000, ActualKnown: true}},
		{"cooling outage retains budget", func(s *BudgetSnapshot) {
			s.Domain = Domain{ID: "shared-cdu-02", Kind: Cooling}
			s.OperationalWatts = 0
		}, Budget{DeficitWatts: 85_000, ActualKnown: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := rackBudget()
			tc.edit(&s)
			got, err := EvaluateBudget(s)
			if err != nil || got != tc.want {
				t.Fatalf("budget = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

func TestEvaluateBudgetRejectsUnprovenArithmetic(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*BudgetSnapshot)
		want error
	}{
		{"unknown unmanaged", func(s *BudgetSnapshot) { s.UnmanagedWatts = nil }, ErrUnknownUnmanaged},
		{"negative unmanaged", func(s *BudgetSnapshot) { s.UnmanagedWatts = watts(-1) }, ErrInvalidBudget},
		{"negative commitment", func(s *BudgetSnapshot) { s.CommittedWatts = -1 }, ErrInvalidBudget},
		{"negative reservation", func(s *BudgetSnapshot) { s.ReservedWatts = -1 }, ErrInvalidBudget},
		{"negative margin", func(s *BudgetSnapshot) { s.SafetyMarginWatts = -1 }, ErrInvalidBudget},
		{"negative actual", func(s *BudgetSnapshot) { s.ActualManagedWatts = watts(-1) }, ErrInvalidBudget},
		{"limit above qualification", func(s *BudgetSnapshot) { s.OperationalWatts = 120_000 }, ErrInvalidBudget},
		{"qualification above rating", func(s *BudgetSnapshot) { s.QualifiedWatts = 130_000 }, ErrInvalidBudget},
		{"unknown domain kind", func(s *BudgetSnapshot) { s.Domain.Kind = "GPU" }, ErrInvalidBudget},
		{"missing domain ID", func(s *BudgetSnapshot) { s.Domain.ID = "" }, ErrInvalidBudget},
		{"missing revision", func(s *BudgetSnapshot) { s.Revision = 0 }, ErrInvalidBudget},
		{"sum overflow", func(s *BudgetSnapshot) { s.CommittedWatts = math.MaxInt64 }, ErrInvalidBudget},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := rackBudget()
			tc.edit(&s)
			got, err := EvaluateBudget(s)
			if !errors.Is(err, tc.want) || got != (Budget{}) {
				t.Fatalf("invalid input returned %+v, %v; want no headroom and %v", got, err, tc.want)
			}
		})
	}
}

// The calculator is only an accounting projection. These tests do not establish
// that a database transition is authorized, durable, or safe to execute.
func FuzzBudgetAccountingConservation(f *testing.F) {
	// The 12 kW envelope and 8 kW reservation match the Facility candidate
	// accounting fixture. Exercise zero and near-int64-boundary values too.
	f.Add(uint64(12000), uint64(8000), uint64(0), uint64(0), uint64(0), false)
	f.Add(uint64(0), uint64(8000), uint64(0), uint64(0), uint64(0), true)
	f.Add(uint64(12000), uint64(8000), uint64(8000), uint64(0), uint64(0), true)
	f.Add(uint64(math.MaxInt64), uint64(math.MaxInt64/4), uint64(math.MaxInt64/4), uint64(math.MaxInt64/4), uint64(math.MaxInt64/4), false)
	f.Fuzz(func(t *testing.T, operational, reserved, committed, unmanaged, margin uint64, cooling bool) {
		const maxPart = uint64(math.MaxInt64 / 4)
		kind := Power
		if cooling {
			kind = Cooling
		}
		s := BudgetSnapshot{
			Domain: Domain{ID: "domain-1", Kind: kind}, Revision: 1,
			RatedWatts: math.MaxInt64, QualifiedWatts: math.MaxInt64,
			OperationalWatts:  int64(operational % (uint64(math.MaxInt64) + 1)),
			ReservedWatts:     int64(reserved % (maxPart + 1)),
			CommittedWatts:    int64(committed % (maxPart + 1)),
			UnmanagedWatts:    watts(int64(unmanaged % (maxPart + 1))),
			SafetyMarginWatts: int64(margin % (maxPart + 1)),
		}
		// No sum can overflow: each charged component is at most MaxInt64/4.
		total := s.ReservedWatts + s.CommittedWatts + *s.UnmanagedWatts + s.SafetyMarginWatts
		check := func(label string, snapshot BudgetSnapshot, net int64) Budget {
			t.Helper()
			b, err := EvaluateBudget(snapshot)
			if err != nil || b.AvailableWatts != max(0, net) || b.DeficitWatts != max(0, -net) || b.ActualKnown || b.ActualOverageWatts != 0 {
				t.Fatalf("%s: budget=%+v err=%v, expected signed headroom=%d and unknown actual", label, b, err, net)
			}
			return b
		}
		net := s.OperationalWatts - total
		before := check("hold", s, net)
		// Move an existing reservation to committed: never double charge it.
		promoted := s
		promoted.CommittedWatts += promoted.ReservedWatts
		promoted.ReservedWatts = 0
		if after := check("commit projection", promoted, net); after != before {
			t.Fatalf("accounting changed during promotion: before=%+v after=%+v", before, after)
		}
		// Only model a release already established by an external authority.
		released := promoted
		released.CommittedWatts -= s.ReservedWatts
		check("release projection", released, net+s.ReservedWatts)
		// A derating changes the operational envelope, not existing holds.
		derated := s
		derated.OperationalWatts = 0
		check("derating with original holds", derated, -total)
	})
}
