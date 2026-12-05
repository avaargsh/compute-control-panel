// Package facility defines physical capacity accounting independently of the
// Workload lifecycle. A snapshot calculation is not an admission decision or
// a durable reservation; the eventual ledger must enforce both atomically.
package facility

import (
	"errors"
	"math"
	"strings"
)

type ConstraintKind string

const (
	Power   ConstraintKind = "POWER"
	Cooling ConstraintKind = "COOLING"
)

var (
	ErrInvalidBudget    = errors.New("invalid facility capacity budget")
	ErrUnknownUnmanaged = errors.New("facility unmanaged load is unknown")
)

// Domain identifies one shared physical constraint independently of tenants,
// Pools and Providers. Power and cooling are distinct constraints, even
// though both use integer watts (electrical and thermal, respectively).
type Domain struct {
	ID   string
	Kind ConstraintKind
}

// BudgetSnapshot is an accounting input for a single constraint domain at
// one revision. Its caller must establish provenance, freshness and coverage.
// Reserved and Committed must originate from mutually exclusive Allocation
// budget entries. This function cannot establish exclusivity from totals.
type BudgetSnapshot struct {
	Domain            Domain
	Revision          int64
	RatedWatts        int64
	QualifiedWatts    int64
	OperationalWatts  int64
	SafetyMarginWatts int64
	// A pointer distinguishes a measured or explicitly budgeted zero from
	// an unknown non-CCP load. Unknown unmanaged load must fail closed.
	UnmanagedWatts *int64
	ReservedWatts  int64
	CommittedWatts int64
	// ActualManagedWatts covers the same managed load as CommittedWatts,
	// not the whole facility meter. Unknown is not zero. Actual is for
	// overage detection and is never deducted a second time.
	ActualManagedWatts *int64
}

type Budget struct {
	AvailableWatts     int64
	DeficitWatts       int64
	ActualKnown        bool
	ActualOverageWatts int64
}

// EvaluateBudget calculates conservative accounting headroom. A derated
// domain may be overcommitted: report the deficit and zero availability,
// rather than discarding its outstanding commitments. No result authorizes
// workload placement, releases capacity or validates facility evidence.
func EvaluateBudget(s BudgetSnapshot) (Budget, error) {
	if s.Domain.ID == "" || strings.TrimSpace(s.Domain.ID) != s.Domain.ID || strings.ContainsRune(s.Domain.ID, 0) ||
		(s.Domain.Kind != Power && s.Domain.Kind != Cooling) || s.Revision <= 0 ||
		s.RatedWatts <= 0 || s.QualifiedWatts < 0 || s.QualifiedWatts > s.RatedWatts ||
		s.OperationalWatts < 0 || s.OperationalWatts > s.QualifiedWatts ||
		s.SafetyMarginWatts < 0 || s.ReservedWatts < 0 || s.CommittedWatts < 0 ||
		(s.ActualManagedWatts != nil && *s.ActualManagedWatts < 0) {
		return Budget{}, ErrInvalidBudget
	}
	if s.UnmanagedWatts == nil {
		return Budget{}, ErrUnknownUnmanaged
	}
	total := int64(0)
	for _, part := range []int64{s.SafetyMarginWatts, *s.UnmanagedWatts, s.ReservedWatts, s.CommittedWatts} {
		if part < 0 || part > math.MaxInt64-total {
			return Budget{}, ErrInvalidBudget
		}
		total += part
	}
	var b Budget
	if total > s.OperationalWatts {
		b.DeficitWatts = total - s.OperationalWatts
	} else {
		b.AvailableWatts = s.OperationalWatts - total
	}
	if s.ActualManagedWatts != nil {
		b.ActualKnown = true
		b.ActualOverageWatts = max(0, *s.ActualManagedWatts-s.CommittedWatts)
	}
	return b, nil
}
