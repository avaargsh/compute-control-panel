package observation

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

type signedThermalFixture struct {
	topology   *FacilityTopology
	b          ThermalBudgetClaim
	d          ThermalDemandClaim
	p          ThermalEvidencePolicy
	bKey, dKey ed25519.PrivateKey
	bSig, dSig []byte
	now        time.Time
}

func signedThermal(t *testing.T) signedThermalFixture {
	t.Helper()
	topology, budget, demand, now, _ := budgetFixture(t)
	bPub, bKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dPub, dKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	binding := ThermalAllocationBinding{
		Scope:                 ThermalAllocationScope{TenantID: labHost.TenantID, ProjectID: "project-a", WorkloadID: "workload-a", AllocationID: "allocation-a", ProviderID: labHost.ProviderID, PoolID: "pool-a"},
		WorkloadRequestDigest: "sha256:" + strings.Repeat("a", 64), CreateOperationID: "create-a", CreateRequestDigest: "sha256:" + strings.Repeat("b", 64),
		Generation: 1, WorkloadVersion: 1, AllocationVersion: 1, CreateVersion: 1,
	}
	f := signedThermalFixture{
		topology: topology, b: ThermalBudgetClaim{KeyID: "facility-key", Snapshot: budget}, d: ThermalDemandClaim{KeyID: "demand-key", Allocation: binding, Demand: demand},
		p: ThermalEvidencePolicy{FacilityID: "dc-1", TopologyRevision: "rev-1", BudgetRevision: budget.BudgetRevision, DemandRevision: demand.DemandRevision, Allocation: binding,
			Budget: ThermalSignerPolicy{AuthorityID: budget.AuthorityID, KeyID: "facility-key", PublicKey: bPub, ValidFrom: now.Add(-time.Minute), ValidUntil: now.Add(time.Minute), MaxAge: 20 * time.Second},
			Demand: ThermalSignerPolicy{AuthorityID: demand.AuthorityID, KeyID: "demand-key", PublicKey: dPub, ValidFrom: now.Add(-time.Minute), ValidUntil: now.Add(15 * time.Second), MaxAge: 10 * time.Second}},
		bKey: bKey, dKey: dKey, now: now,
	}
	f.sign(t, true)
	return f
}

func (f *signedThermalFixture) sign(t *testing.T, bindBudget bool) {
	t.Helper()
	b, err := ThermalBudgetSigningBytes(f.b)
	if err != nil {
		t.Fatal(err)
	}
	f.bSig = ed25519.Sign(f.bKey, b)
	if bindBudget {
		f.d.BudgetSHA256 = thermalPayloadDigest(b)
	}
	d, err := ThermalDemandSigningBytes(f.d)
	if err != nil {
		t.Fatal(err)
	}
	f.dSig = ed25519.Sign(f.dKey, d)
}

func (f signedThermalFixture) assess() (VerifiedThermalAssessment, error) {
	return f.topology.AssessSignedThermalBudget(f.now, f.b, f.bSig, f.d, f.dSig, f.p)
}

func TestSignedThermalBudgetPreservesBoundIdentityAndEarliestExpiry(t *testing.T) {
	f := signedThermal(t)
	v, err := f.assess()
	a := v.Assessment()
	b, d := v.Digests()
	if err != nil || a.Outcome != ThermalBudgetExceeded || a.Admitted || v.Allocation() != f.p.Allocation ||
		b != f.d.BudgetSHA256 || !thermalDigest.MatchString(d) || b == d || !a.ExpiresAt.Equal(f.d.Demand.ObservedAt.Add(f.p.Demand.MaxAge)) ||
		!v.FreshAt(f.now) || v.FreshAt(f.now.Add(-time.Nanosecond)) || v.FreshAt(a.ExpiresAt) {
		t.Fatalf("unexpected signed assessment %+v %v", a, err)
	}
	// The caller cannot mutate the verified constraint or extend its expiry
	// through either the original declaration or the returned projection.
	a.Constraints[0].DemandWatts = 0
	f.b.Snapshot.Limits[0].EnvelopeWatts = 0
	f.d.Demand.Hosts[0].UpperWatts = 0
	if v.Assessment().Constraints[0].DemandWatts == 0 || v.Assessment().Outcome != ThermalBudgetExceeded {
		t.Fatal("mutated verified result")
	}
	f = signedThermal(t)
	f.d.Demand.Hosts = f.d.Demand.Hosts[:1]
	f.p.Demand.ValidUntil = f.now.Add(4 * time.Second)
	f.sign(t, true)
	v, err = f.assess()
	if err != nil || v.Assessment().Outcome != ThermalBudgetWithinDeclared || v.Assessment().Admitted ||
		!v.Assessment().ExpiresAt.Equal(f.p.Demand.ValidUntil) {
		t.Fatalf("single placement: %+v %v", v.Assessment(), err)
	}
}

func TestSignedThermalBudgetRejectsTamperingReplayAndUntrustedSources(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*signedThermalFixture, *testing.T)
	}{
		{"budget changed", func(f *signedThermalFixture, t *testing.T) { f.b.Snapshot.Limits[0].EnvelopeWatts++ }},
		{"demand changed", func(f *signedThermalFixture, t *testing.T) { f.d.Demand.Hosts[0].UpperWatts++ }},
		{"commitment changed", func(f *signedThermalFixture, t *testing.T) { f.b.Snapshot.Limits[0].CommittedWatts++ }},
		{"valid signatures for different budgets", func(f *signedThermalFixture, t *testing.T) { f.b.Snapshot.Limits[0].EnvelopeWatts++; f.sign(t, false) }},
		{"reordered budget", func(f *signedThermalFixture, t *testing.T) { slices.Reverse(f.b.Snapshot.Limits) }},
		{"swap signatures", func(f *signedThermalFixture, t *testing.T) { f.bSig, f.dSig = f.dSig, f.bSig }},
		{"wrong budget key", func(f *signedThermalFixture, t *testing.T) {
			f.p.Budget.PublicKey = make(ed25519.PublicKey, ed25519.PublicKeySize)
		}},
		{"wrong demand key id", func(f *signedThermalFixture, t *testing.T) { f.p.Demand.KeyID = "other" }},
		{"same key", func(f *signedThermalFixture, t *testing.T) {
			f.dKey = f.bKey
			f.p.Demand.PublicKey = f.p.Budget.PublicKey
			f.sign(t, true)
		}},
		{"same authority", func(f *signedThermalFixture, t *testing.T) {
			f.p.Demand.AuthorityID = f.p.Budget.AuthorityID
			f.d.Demand.AuthorityID = f.p.Budget.AuthorityID
			f.sign(t, true)
		}},
		{"wrong policy facility", func(f *signedThermalFixture, t *testing.T) { f.p.FacilityID = "dc-other" }},
		{"wrong topology revision", func(f *signedThermalFixture, t *testing.T) { f.p.TopologyRevision = "old" }},
		{"wrong budget revision", func(f *signedThermalFixture, t *testing.T) { f.p.BudgetRevision = "old" }},
		{"wrong demand revision", func(f *signedThermalFixture, t *testing.T) { f.p.DemandRevision = "old" }},
		{"replayed allocation generation", func(f *signedThermalFixture, t *testing.T) { f.p.Allocation.Generation++ }},
		{"replayed allocation version", func(f *signedThermalFixture, t *testing.T) { f.p.Allocation.AllocationVersion++ }},
		{"replayed workload version", func(f *signedThermalFixture, t *testing.T) { f.p.Allocation.WorkloadVersion++ }},
		{"replayed operation version", func(f *signedThermalFixture, t *testing.T) { f.p.Allocation.CreateVersion++ }},
		{"changed request", func(f *signedThermalFixture, t *testing.T) {
			f.p.Allocation.WorkloadRequestDigest = "sha256:" + strings.Repeat("c", 64)
		}},
		{"different allocation", func(f *signedThermalFixture, t *testing.T) { f.p.Allocation.Scope.AllocationID = "other" }},
		{"cross tenant demand with valid signature", func(f *signedThermalFixture, t *testing.T) {
			f.p.Allocation.Scope.TenantID = "tenant-other"
			f.d.Allocation = f.p.Allocation
			f.sign(t, true)
		}},
		{"cross provider demand with valid signature", func(f *signedThermalFixture, t *testing.T) {
			f.p.Allocation.Scope.ProviderID = "provider-other"
			f.d.Allocation = f.p.Allocation
			f.sign(t, true)
		}},
		{"valid signed foreign host", func(f *signedThermalFixture, t *testing.T) {
			f.d.Demand.Hosts[0].Host.NodeUID = "replacement"
			f.sign(t, true)
		}},
		{"invalid utf8 host", func(f *signedThermalFixture, t *testing.T) {
			f.d.Demand.Hosts[0].Host.NodeUID = "bad\xff"
			f.sign(t, true)
		}},
		{"expired key", func(f *signedThermalFixture, t *testing.T) { f.p.Demand.ValidUntil = f.now }},
		{"before key valid", func(f *signedThermalFixture, t *testing.T) { f.p.Budget.ValidFrom = f.now }},
		{"age boundary", func(f *signedThermalFixture, t *testing.T) { f.p.Demand.MaxAge = f.now.Sub(f.d.Demand.ObservedAt) }},
		{"unbounded max age", func(f *signedThermalFixture, t *testing.T) { f.p.Budget.MaxAge = 2 * time.Hour }},
		{"declared expired", func(f *signedThermalFixture, t *testing.T) { f.d.Demand.ExpiresAt = f.now; f.sign(t, true) }},
		{"future budget", func(f *signedThermalFixture, t *testing.T) {
			f.b.Snapshot.ObservedAt = f.now.Add(time.Second)
			f.sign(t, true)
		}},
		{"signed missing constraint", func(f *signedThermalFixture, t *testing.T) {
			f.b.Snapshot.Limits = f.b.Snapshot.Limits[1:]
			f.sign(t, true)
		}},
		{"missing signature", func(f *signedThermalFixture, t *testing.T) { f.dSig = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := signedThermal(t)
			tc.change(&f, t)
			v, err := f.assess()
			b, d := v.Digests()
			if !errors.Is(err, ErrThermalBudgetUnproven) || v.FreshAt(f.now) || v.Assessment().Outcome != ThermalBudgetUnproven || v.Assessment().Admitted || b != "" || d != "" || v.Allocation() != (ThermalAllocationBinding{}) {
				t.Fatalf("untrusted result %+v %v", v.Assessment(), err)
			}
		})
	}
}

func TestSignedThermalBudgetCanonicalTimeAndDomainSeparation(t *testing.T) {
	f := signedThermal(t)
	b, err := ThermalBudgetSigningBytes(f.b)
	if err != nil {
		t.Fatal(err)
	}
	d, err := ThermalDemandSigningBytes(f.d)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(b), "ccp/thermal-budget/v1\x00") || !strings.HasPrefix(string(d), "ccp/thermal-demand/v1\x00") {
		t.Fatal("missing v1 signature domain")
	}
	zone := time.FixedZone("site", 8*3600)
	f.b.Snapshot.ObservedAt = f.b.Snapshot.ObservedAt.In(zone)
	f.b.Snapshot.ExpiresAt = f.b.Snapshot.ExpiresAt.In(zone)
	f.d.Demand.ObservedAt = f.d.Demand.ObservedAt.In(zone)
	f.d.Demand.ExpiresAt = f.d.Demand.ExpiresAt.In(zone)
	if v, err := f.assess(); err != nil || !v.FreshAt(f.now) {
		t.Fatalf("same instants rejected: %v", err)
	}
}
