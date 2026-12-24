package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/observation"
)

func TestFacilityShadowDecisionUnproven(t *testing.T) {
	var nilRepo *Repository
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		name string
		repo *Repository
		ctx  context.Context
	}{
		{"nil repository", nilRepo, t.Context()},
		{"unconfigured repository", &Repository{}, t.Context()},
		{"canceled context", &Repository{}, ctx},
		{"missing context", &Repository{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.repo.EvaluateFacilityShadowCandidate(tc.ctx, observation.VerifiedFacilityAssessment{})
			if !errors.Is(err, ErrThermalShadowUnproven) || got != (FacilityShadowDecision{Verdict: FacilityShadowUnknown, Reason: FacilityShadowEvidenceUnproven}) {
				t.Fatalf("unproven decision %+v %v", got, err)
			}
		})
	}
}
