package observation

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

type signedJointFixture struct {
	thermal    signedThermalFixture
	b          PowerBudgetClaim
	d          PowerDemandClaim
	bKey, dKey ed25519.PrivateKey
	bSig, dSig []byte
	p          PowerEvidencePolicy
}

func signedJoint(t *testing.T) signedJointFixture {
	t.Helper()
	f := signedThermal(t)
	_, budget, draw, _, _, _ := jointBudgetFixture(t)
	budget.ObservedAt, budget.ExpiresAt = f.b.Snapshot.ObservedAt, f.b.Snapshot.ExpiresAt
	draw.ObservedAt, draw.ExpiresAt = f.d.Demand.ObservedAt, f.d.Demand.ExpiresAt
	digest, err := f.topology.BudgetTopologyDigest("dc-1")
	if err != nil {
		t.Fatal(err)
	}
	bPub, bKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dPub, dKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	j := signedJointFixture{thermal: f,
		b:    PowerBudgetClaim{KeyID: "electrical-key", Snapshot: budget, TopologySHA256: digest},
		d:    PowerDemandClaim{KeyID: "electrical-demand-key", Allocation: f.p.Allocation, Demand: draw},
		bKey: bKey, dKey: dKey,
		p: PowerEvidencePolicy{TopologySHA256: digest, BudgetRevision: budget.BudgetRevision,
			Budget: ThermalSignerPolicy{AuthorityID: budget.AuthorityID, KeyID: "electrical-key", PublicKey: bPub, ValidFrom: f.now.Add(-time.Minute), ValidUntil: f.now.Add(time.Minute), MaxAge: 20 * time.Second},
			Demand: ThermalSignerPolicy{AuthorityID: draw.AuthorityID, KeyID: "electrical-demand-key", PublicKey: dPub, ValidFrom: f.now.Add(-time.Minute), ValidUntil: f.now.Add(5 * time.Second), MaxAge: 10 * time.Second}},
	}
	j.sign(t, true, true)
	return j
}

func (f *signedJointFixture) sign(t *testing.T, bindPower, bindThermal bool) {
	t.Helper()
	b, err := PowerBudgetSigningBytes(f.b)
	if err != nil {
		t.Fatal(err)
	}
	f.bSig = ed25519.Sign(f.bKey, b)
	if bindPower {
		f.d.BudgetSHA256 = thermalPayloadDigest(b)
	}
	if bindThermal {
		b, err := ThermalBudgetSigningBytes(f.thermal.b)
		if err != nil {
			t.Fatal(err)
		}
		d, err := ThermalDemandSigningBytes(f.thermal.d)
		if err != nil {
			t.Fatal(err)
		}
		f.d.CoolingBudgetSHA256, f.d.CoolingDemandSHA256 = thermalPayloadDigest(b), thermalPayloadDigest(d)
	}
	d, err := PowerDemandSigningBytes(f.d)
	if err != nil {
		t.Fatal(err)
	}
	f.dSig = ed25519.Sign(f.dKey, d)
}

func (f signedJointFixture) assess() (VerifiedFacilityAssessment, error) {
	return f.thermal.topology.AssessSignedFacilityBudget(f.thermal.now,
		SignedPowerEvidence{Budget: f.b, Demand: f.d, BudgetSignature: f.bSig, DemandSignature: f.dSig}, f.p,
		SignedCoolingEvidence{Budget: f.thermal.b, Demand: f.thermal.d, BudgetSignature: f.thermal.bSig, DemandSignature: f.thermal.dSig}, f.thermal.p)
}

func TestSignedFacilityBudgetBindingExpiryAndImmutability(t *testing.T) {
	f := signedJoint(t)
	v, err := f.assess()
	a := v.Assessment()
	digests := v.Digests()
	if err != nil || a.Outcome != FacilityBudgetExceeded || a.Admitted || a.Power.Admitted || a.Cooling.Admitted ||
		v.Allocation() != f.thermal.p.Allocation || digests.TopologySHA256 != f.p.TopologySHA256 ||
		digests.PowerBudgetSHA256 != f.d.BudgetSHA256 || digests.CoolingBudgetSHA256 != f.d.CoolingBudgetSHA256 ||
		digests.CoolingDemandSHA256 != f.d.CoolingDemandSHA256 || !thermalDigest.MatchString(digests.PowerDemandSHA256) ||
		!a.ExpiresAt.Equal(f.p.Demand.ValidUntil) || !v.FreshAt(f.thermal.now) || v.FreshAt(a.ExpiresAt) || v.FreshAt(f.thermal.now.Add(-time.Nanosecond)) {
		t.Fatalf("unexpected verified joint result %+v %v", a, err)
	}
	e := v.PowerEvidence()
	want, err := PowerDemandSigningBytes(f.d)
	if err != nil || !slices.Equal(e.DemandPayload, want) || !ed25519.Verify(f.p.Demand.PublicKey, e.DemandPayload, e.DemandSignature) ||
		!ed25519.Verify(f.p.Budget.PublicKey, e.BudgetPayload, e.BudgetSignature) {
		t.Fatal("lost exact signed evidence")
	}
	a.Power.Constraints[0].DemandWatts = 0
	a.Cooling.HostCharges[0].Watts = 0
	e.DemandPayload[0] ^= 1
	e.BudgetSignature[0] ^= 1
	f.dSig[0] ^= 1
	f.bSig[0] ^= 1
	if v.Assessment().Power.Constraints[0].DemandWatts == 0 || v.Assessment().Cooling.HostCharges[0].Watts == 0 ||
		!slices.Equal(v.PowerEvidence().DemandPayload, want) ||
		!ed25519.Verify(f.p.Budget.PublicKey, v.PowerEvidence().BudgetPayload, v.PowerEvidence().BudgetSignature) ||
		!ed25519.Verify(f.p.Demand.PublicKey, v.PowerEvidence().DemandPayload, v.PowerEvidence().DemandSignature) {
		t.Fatal("mutable verified evidence")
	}

	f = signedJoint(t)
	f.b.Snapshot.Limits[2].EnvelopeWatts = 23000
	f.thermal.b.Snapshot.Limits[3].EnvelopeWatts = 24000
	f.thermal.sign(t, true)
	f.sign(t, true, true)
	f.thermal.p.Demand.ValidUntil = f.thermal.now.Add(2 * time.Second)
	v, err = f.assess()
	if err != nil || v.Assessment().Outcome != FacilityBudgetWithinDeclared || v.Assessment().Admitted ||
		!v.Assessment().ExpiresAt.Equal(f.thermal.p.Demand.ValidUntil) {
		t.Fatalf("within both constraints must remain advisory: %+v %v", v.Assessment(), err)
	}
}

func TestSignedFacilityBudgetRejectsTamperingAndMixing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*signedJointFixture, *testing.T)
	}{
		{"modified power envelope", func(f *signedJointFixture, t *testing.T) { f.b.Snapshot.Limits[0].EnvelopeWatts++ }},
		{"modified power commitment", func(f *signedJointFixture, t *testing.T) { f.b.Snapshot.Limits[0].CommittedWatts++ }},
		{"modified demand watts", func(f *signedJointFixture, t *testing.T) { f.d.Demand.Hosts[0].UpperWatts++ }},
		{"signed different power budget", func(f *signedJointFixture, t *testing.T) {
			f.b.Snapshot.Limits[0].CommittedWatts++
			f.sign(t, false, true)
		}},
		{"valid new cooling budget not bound", func(f *signedJointFixture, t *testing.T) {
			f.thermal.b.Snapshot.Limits[0].EnvelopeWatts++
			f.thermal.sign(t, true)
		}},
		{"valid new cooling demand not bound", func(f *signedJointFixture, t *testing.T) {
			f.thermal.d.Demand.Hosts[0].UpperWatts++
			f.thermal.sign(t, true)
		}},
		{"foreign allocation generation", func(f *signedJointFixture, t *testing.T) { f.d.Allocation.Generation++; f.sign(t, true, true) }},
		{"foreign pool", func(f *signedJointFixture, t *testing.T) {
			f.d.Allocation.Scope.PoolID = "other"
			f.sign(t, true, true)
		}},
		{"mismatched valid host sets", func(f *signedJointFixture, t *testing.T) {
			f.d.Demand.Hosts = f.d.Demand.Hosts[:1]
			f.thermal.d.Demand.Hosts = f.thermal.d.Demand.Hosts[1:]
			f.thermal.sign(t, true)
			f.sign(t, true, true)
		}},
		{"wrong power plan", func(f *signedJointFixture, t *testing.T) { f.d.Demand.DemandRevision = "other"; f.sign(t, true, true) }},
		{"missing feed signed", func(f *signedJointFixture, t *testing.T) {
			f.b.Snapshot.Limits = f.b.Snapshot.Limits[:3]
			f.sign(t, true, true)
		}},
		{"invalid host signed", func(f *signedJointFixture, t *testing.T) {
			f.d.Demand.Hosts[0].Host.NodeUID = "replacement"
			f.sign(t, true, true)
		}},
		{"wrong source key", func(f *signedJointFixture, t *testing.T) {
			f.p.Budget.PublicKey = make(ed25519.PublicKey, ed25519.PublicKeySize)
		}},
		{"wrong budget revision", func(f *signedJointFixture, t *testing.T) { f.p.BudgetRevision = "other" }},
		{"expired power key", func(f *signedJointFixture, t *testing.T) { f.p.Demand.ValidUntil = f.thermal.now }},
		{"expired cooling key", func(f *signedJointFixture, t *testing.T) { f.thermal.p.Demand.ValidUntil = f.thermal.now }},
		{"expired power max age", func(f *signedJointFixture, t *testing.T) {
			f.p.Budget.MaxAge = f.thermal.now.Sub(f.b.Snapshot.ObservedAt)
		}},
		{"future power demand", func(f *signedJointFixture, t *testing.T) {
			f.d.Demand.ObservedAt = f.thermal.now.Add(time.Second)
			f.sign(t, true, true)
		}},
		{"swapped electrical signatures", func(f *signedJointFixture, t *testing.T) { f.bSig, f.dSig = f.dSig, f.bSig }},
		{"cooling signature substituted", func(f *signedJointFixture, t *testing.T) { f.dSig = f.thermal.dSig }},
		{"missing power signature", func(f *signedJointFixture, t *testing.T) { f.bSig = nil }},
		{"untrusted topology pin", func(f *signedJointFixture, t *testing.T) { f.p.TopologySHA256 = "sha256:" + strings.Repeat("a", 64) }},
		{"wrong signed topology", func(f *signedJointFixture, t *testing.T) {
			f.b.TopologySHA256 = "sha256:" + strings.Repeat("b", 64)
			f.sign(t, true, true)
		}},
		{"same revision source drift with identical arithmetic", func(f *signedJointFixture, t *testing.T) {
			for _, r := range f.thermal.topology.routes {
				r.Redfish.sourceID = "changed-bmc"
				break
			}
			a, err := f.thermal.topology.AssessFacilityBudget(f.thermal.now, f.b.Snapshot, f.d.Demand, f.thermal.b.Snapshot, f.thermal.d.Demand)
			if err != nil || a.Outcome != FacilityBudgetExceeded {
				t.Fatalf("fixture must preserve unsigned result: %+v %v", a, err)
			}
		}},
		{"cross dimension authority collision", func(f *signedJointFixture, t *testing.T) {
			f.p.Demand.AuthorityID = f.thermal.p.Budget.AuthorityID
			f.d.Demand.AuthorityID = f.p.Demand.AuthorityID
			f.sign(t, true, true)
		}},
		{"cross dimension public key collision", func(f *signedJointFixture, t *testing.T) {
			f.p.Demand.PublicKey = f.thermal.p.Budget.PublicKey
			f.dKey = f.thermal.bKey
			f.sign(t, true, true)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := signedJoint(t)
			tc.change(&f, t)
			v, err := f.assess()
			if !errors.Is(err, ErrFacilityBudgetUnproven) || v.FreshAt(f.thermal.now) || v.Assessment().Outcome != FacilityBudgetUnproven || v.Assessment().Admitted ||
				v.Digests() != (FacilityEvidenceDigests{}) || v.Allocation() != (ThermalAllocationBinding{}) || !reflect.DeepEqual(v.PowerEvidence(), SignedPowerPayloads{}) {
				t.Fatalf("partial or untrusted receipt: %+v %v", v.Assessment(), err)
			}
		})
	}
}

func TestBudgetTopologyDigestOrderAndFacilityScope(t *testing.T) {
	f := signedJoint(t)
	original := f.p.TopologySHA256
	if !thermalDigest.MatchString(original) {
		t.Fatal("bad topology digest")
	}
	var routes []FacilityHostRoute
	var cdus []FacilityCDURoute
	seen := map[[2]string]bool{}
	for _, r := range f.thermal.topology.routes {
		routes = append(routes, r)
	}
	for _, rs := range f.thermal.topology.cooling {
		for _, r := range rs {
			k := [2]string{r.Redfish.sourceID, r.Redfish.cduID}
			if !seen[k] {
				seen[k] = true
				cdus = append(cdus, r)
			}
		}
	}
	slices.Reverse(routes)
	slices.Reverse(cdus)
	reversed, err := NewFacilityTopology("rev-1", routes, cdus)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reversed.BudgetTopologyDigest("dc-1")
	if err != nil || got != original {
		t.Fatalf("noncanonical topology: %s %v", got, err)
	}
	if _, err := reversed.BudgetTopologyDigest("absent"); err == nil {
		t.Fatal("unknown facility accepted")
	}
	routes[0].PowerDomainIDs = []string{"other-feed"}
	drift, err := NewFacilityTopology("rev-1", routes, cdus)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := drift.BudgetTopologyDigest("dc-1")
	if err != nil || changed == original {
		t.Fatal("power wiring drift not bound")
	}
	// UTC normalization preserves the domain-separated signatures.
	zone := time.FixedZone("site", 8*3600)
	f.b.Snapshot.ObservedAt = f.b.Snapshot.ObservedAt.In(zone)
	f.b.Snapshot.ExpiresAt = f.b.Snapshot.ExpiresAt.In(zone)
	f.d.Demand.ObservedAt = f.d.Demand.ObservedAt.In(zone)
	f.d.Demand.ExpiresAt = f.d.Demand.ExpiresAt.In(zone)
	if v, err := f.assess(); err != nil || !v.FreshAt(f.thermal.now) {
		t.Fatalf("same instants rejected: %v", err)
	}
	b, _ := PowerBudgetSigningBytes(f.b)
	d, _ := PowerDemandSigningBytes(f.d)
	if !strings.HasPrefix(string(b), "ccp/power-budget/v1\x00") || !strings.HasPrefix(string(d), "ccp/power-demand/v1\x00") {
		t.Fatal("missing signature domains")
	}
}

func TestSignedFacilitySignerAttributions(t *testing.T) {
	f := signedJoint(t)
	v, err := f.assess()
	if err != nil {
		t.Fatal(err)
	}
	d := v.Digests()
	got := v.SignerAttributions()
	want := [4]FacilitySignerAttribution{
		facilitySignerAttribution("power-budget", f.p.Budget, d.PowerBudgetSHA256, f.bSig),
		facilitySignerAttribution("power-demand", f.p.Demand, d.PowerDemandSHA256, f.dSig),
		facilitySignerAttribution("cooling-budget", f.thermal.p.Budget, d.CoolingBudgetSHA256, f.thermal.bSig),
		facilitySignerAttribution("cooling-demand", f.thermal.p.Demand, d.CoolingDemandSHA256, f.thermal.dSig),
	}
	if got != want || got[0].PublicKeySHA256 != thermalPayloadDigest(f.p.Budget.PublicKey) ||
		got[2].SignatureSHA256 != thermalPayloadDigest(f.thermal.bSig) {
		t.Fatalf("unexpected signer attribution: %+v", got)
	}
	got[0].PublicKeySHA256 = ""
	f.p.Budget.PublicKey[0] ^= 1
	f.thermal.bSig[0] ^= 1
	if v.SignerAttributions() != want {
		t.Fatal("verified signer attribution mutated")
	}
	if (VerifiedFacilityAssessment{}).SignerAttributions() != ([4]FacilitySignerAttribution{}) {
		t.Fatal("zero receipt exposed signer attribution")
	}
}
