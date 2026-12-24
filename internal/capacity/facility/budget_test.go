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
