package postgres

import (
	"context"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

func capacitySummarySource(req provider.Request, namespace, name, uid, quantity string) (provider.KueueV1Beta2QueueBindingCandidate, provider.KueueCapacityByteMapping) {
	source, mapping := kueueCapacityEvidenceFixture(req, namespace, name, uid)
	source.Binding.Job.KueueWorkload.Name = name + "-queue"
	source.Binding.Job.KueueWorkload.UID = uid + "-queue"
	source.Binding.Job.KueuePodSetAssignmentsJSON = strings.Replace(source.Binding.Job.KueuePodSetAssignmentsJSON, "24Gi", quantity, 1)
	return source, mapping
}

func TestKueueCapacitySummaryAccumulator(t *testing.T) {
	project := func(id, quantity, cluster, revision, queueUID string) provider.KueuePinnedCapacityReservation {
		t.Helper()
		req := provider.Request{OperationID: "create-" + id, TenantID: "tenant-a", WorkloadID: "workload-" + id,
			ProviderID: "provider-a", IdempotencyKey: "idem-" + id, RequestDigest: "sha256:" + strings.Repeat("a", 64),
			DesiredGeneration: 1, Kind: operation.Create}
		ns, name, uid := "tenant-a", "job-"+id, "uid-"+id
		source, mapping := capacitySummarySource(req, ns, name, uid, quantity)
		mapping.ClusterID, mapping.Revision = cluster, revision
		source.Binding.ClusterQueue.UID = queueUID
		pins := lockedCapacityPin{pin: provider.KueueCreatePin{Namespace: ns, Name: name, UID: uid, Request: req}}
		p, err := provider.AdvancePinnedKueueCapacityReservation(context.Background(), pins, ns, req,
			provider.KueuePinnedCapacityReservation{}, source, mapping, 1)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	a := newKueueCapacitySummaryAccumulator()
	first := project("a", "24Gi", "cluster-a", "rev-a", "cq-a")
	second := project("b", "16Gi", "cluster-a", "rev-a", "cq-a")
	for i, p := range []provider.KueuePinnedCapacityReservation{
		first, second,
		project("a", "24Gi", "cluster-b", "rev-a", "cq-a"), // identical source UID in a different cluster
		project("c", "24Gi", "cluster-a", "rev-b", "cq-a"),
		project("d", "24Gi", "cluster-a", "rev-a", "cq-recreated"),
	} {
		if err := a.add(p, i != 1); err != nil {
			t.Fatal(err)
		}
	}
	if len(a.groups) != 4 || a.groups[0].RetainedEvidenceBytes != 40<<30 || a.groups[0].UnconfirmedLineageBytes != 16<<30 ||
		a.groups[0].EvidenceRows != 2 || a.groups[0].UnconfirmedLineageRows != 1 {
		t.Fatalf("unexpected retained evidence: %+v", a.groups)
	}
	for _, g := range a.groups[1:] {
		if g.RetainedEvidenceBytes != 24<<30 || g.EvidenceRows != 1 || g.UnconfirmedLineageRows != 0 {
			t.Fatalf("mixed scopes: %+v", g)
		}
	}
	if err := a.add(first, true); err == nil {
		t.Fatal("duplicate source accepted")
	}
	if err := a.add(project("a", "24Gi", "cluster-a", "rev-b", "cq-a"), true); err == nil {
		t.Fatal("duplicate source hidden behind a mapping revision")
	}
	forged := project("e", "24Gi", "cluster-a", "rev-a", "cq-a")
	forged.Reservation.ReservedBytes++
	if err := a.add(forged, true); err == nil {
		t.Fatal("forged quantity accepted")
	}
	forged = project("e", "24Gi", "cluster-a", "rev-a", "cq-a")
	forged.CreatePin.UID = "wrong-pin"
	if err := a.add(forged, true); err == nil {
		t.Fatal("wrong pin accepted")
	}
	// A valid individual signed-BIGINT charge can still exceed the subtotal.
	b := newKueueCapacitySummaryAccumulator()
	if err := b.add(project("x", "4Ei", "cluster-a", "rev-a", "cq-a"), true); err != nil {
		t.Fatal(err)
	}
	if err := b.add(project("y", "4Ei", "cluster-a", "rev-a", "cq-a"), true); err == nil || b.groups[0].RetainedEvidenceBytes != 4<<60 {
		t.Fatal("overflow changed retained subtotal")
	}
	b.count = maxKueueCapacitySummaryRows
	if err := b.add(project("z", "1", "cluster-a", "rev-a", "cq-a"), true); err == nil {
		t.Fatal("unbounded summary accepted")
	}
}
