package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

func TestThermalShadowClaimCoverageExactSet(t *testing.T) {
	p := ReleaseCommitFence{TenantID: "tenant", WorkloadID: "workload", AllocationID: "alloc", ProviderID: "provider",
		CreateOperationID: "create", DeleteOperationID: "delete", TargetResourceID: "default/job", TargetResourceUID: "uid",
		AllocationGeneration: 1, DeleteGeneration: 2, CreateOperationVersion: 2, DeleteOperationVersion: 5}
	c, signed, v, _ := signedSameTxFixture(t, p, time.Now().UTC())
	pin := *c.PreDeleteSnapshot
	d2 := pin.Devices[0]
	d2.Device = "device-b"
	pin.Devices = append(pin.Devices, d2)
	c.PreDeleteSnapshot = &pin
	a := ThermalShadowDevicePreflight{Verifier: v, Candidate: c, Signed: signed}
	b := a
	b.Signed.Event.AllocatedDevice = d2
	b.Signed.Event.EventID += "-second"
	b.Candidate.PriorPodClaim.Claim.Device = d2
	b.Candidate.ClaimUnallocated.PreviousDevice = d2
	// This tests only exact set matching, not the later cryptographic checks.
	for _, batch := range [][]ThermalShadowDevicePreflight{{a, b}, {b, a}} {
		if !exactThermalClaimCoverage(pin, batch) {
			t.Fatal("exact device set rejected")
		}
	}
	for _, test := range []struct {
		name string
		edit func(*ThermalShadowDevicePreflight)
	}{
		{"duplicate", func(x *ThermalShadowDevicePreflight) { x.Signed.Event.AllocatedDevice = a.Signed.Event.AllocatedDevice }},
		{"foreign-device", func(x *ThermalShadowDevicePreflight) { x.Signed.Event.AllocatedDevice.Device = "foreign" }},
		{"foreign-cluster", func(x *ThermalShadowDevicePreflight) { x.Signed.Event.ClusterID = "foreign" }},
		{"foreign-pod", func(x *ThermalShadowDevicePreflight) { x.Signed.Event.PodUID = "foreign" }},
		{"foreign-node", func(x *ThermalShadowDevicePreflight) { x.Signed.Event.NodeName = "foreign" }},
		{"other-claim-epoch", func(x *ThermalShadowDevicePreflight) { x.Signed.Event.AllocatedClaimResourceVersion = "other" }},
		{"different-delete", func(x *ThermalShadowDevicePreflight) { x.Candidate.Delete.ID = "other" }},
		{"different-absence-view", func(x *ThermalShadowDevicePreflight) {
			x.Candidate.ClaimUnallocated.CurrentClaim.ResourceVersion = "other"
		}},
		{"different-queue-view", func(x *ThermalShadowDevicePreflight) { x.Candidate.QuotaCleared.WorkloadListResourceVersion = "other" }},
		{"missing-pin", func(x *ThermalShadowDevicePreflight) { x.Candidate.PreDeleteSnapshot = nil }},
		{"missing-verifier", func(x *ThermalShadowDevicePreflight) { x.Verifier = nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			bad := b
			test.edit(&bad)
			if exactThermalClaimCoverage(pin, []ThermalShadowDevicePreflight{a, bad}) {
				t.Fatal("invalid coverage accepted")
			}
		})
	}
	for _, batch := range [][]ThermalShadowDevicePreflight{nil, {a}, {a, b, b}} {
		if exactThermalClaimCoverage(pin, batch) {
			t.Fatal("wrong cardinality accepted")
		}
	}
	badPin := pin
	badPin.Devices = []provider.DRAAllocatedDevice{d2, d2}
	if exactThermalClaimCoverage(badPin, []ThermalShadowDevicePreflight{a, b}) {
		t.Fatal("duplicate pinned device accepted")
	}
}

func TestThermalShadowClaimCoverageRejectsUnscopedInput(t *testing.T) {
	var r *Repository
	n, err := r.RecordThermalShadowClaimCoverage(context.Background(), observation.ThermalAllocationScope{}, "", nil)
	if n != 0 || !errors.Is(err, ErrThermalShadowReleaseUnproven) {
		t.Fatalf("unscoped coverage appended %d %v", n, err)
	}
}
