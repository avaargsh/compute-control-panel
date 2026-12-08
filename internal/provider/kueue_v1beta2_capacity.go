package provider

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

const KueueCapacityReservationV1 = "kueue-v1beta2-logical-bytes-v1"

// KueueCapacityByteMapping is a server-owned, versioned mapping declaration.
// The caller must authenticate its association with the exact reader/cluster
// and Kueue DeviceClass capacity source. A name or suffix alone cannot prove
// a resource's unit. This narrow candidate only supports qualified resources.
type KueueCapacityByteMapping struct {
	ClusterID    string
	Revision     string
	ResourceName string
	FlavorName   string
	Unit         string
}

func (m KueueCapacityByteMapping) valid() bool {
	if !validDRAIdentity(m.ClusterID) || !validDRAIdentity(m.Revision) ||
		!validKubeName(m.FlavorName) || m.Unit != "bytes" {
		return false
	}
	parts := strings.Split(m.ResourceName, "/")
	if len(parts) != 2 || len(parts[0]) > 253 || !validKubeName(parts[1]) {
		return false
	}
	for _, label := range strings.Split(parts[0], ".") {
		if !validKubeName(label) {
			return false
		}
	}
	return true
}

// KueueCapacityReservationCandidate is one absolute logical quota reservation
// with the underlying API identities, raw quantity and CCP read order. It is
// not a physical capacity observation, durable ledger entry, release receipt,
// or authority for an Allocation transition. Never sum successive snapshots.
type KueueCapacityReservationCandidate struct {
	Schema        string
	Mapping       KueueCapacityByteMapping
	Source        KueueV1Beta2QueueBindingCandidate
	PodSet        string
	RawQuantity   string
	ReservedBytes int64
	ReadSequence  uint64
}

// exactKueueCapacityBytes accepts only positive integral native byte quantity
// spellings emitted by the bounded BinarySI/DecimalSI contract. Fractional,
// exponent and milli spellings are unsupported, not rounded or treated as 0.
// All arithmetic is checked before multiplication; no float or new dependency.
func exactKueueCapacityBytes(raw string) (int64, bool) {
	if len(raw) == 0 || len(raw) > 22 || raw[0] < '1' || raw[0] > '9' {
		return 0, false
	}
	i := 1
	for i < len(raw) && raw[i] >= '0' && raw[i] <= '9' {
		i++
	}
	n, err := strconv.ParseInt(raw[:i], 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	var scale int64
	switch raw[i:] {
	case "":
		scale = 1
	case "Ki":
		scale = 1 << 10
	case "Mi":
		scale = 1 << 20
	case "Gi":
		scale = 1 << 30
	case "Ti":
		scale = 1 << 40
	case "Pi":
		scale = 1 << 50
	case "Ei":
		scale = 1 << 60
	case "k":
		scale = 1_000
	case "M":
		scale = 1_000_000
	case "G":
		scale = 1_000_000_000
	case "T":
		scale = 1_000_000_000_000
	case "P":
		scale = 1_000_000_000_000_000
	case "E":
		scale = 1_000_000_000_000_000_000
	default:
		return 0, false
	}
	if n > math.MaxInt64/scale {
		return 0, false
	}
	return n * scale, true
}

func projectKueueCapacityReservation(source KueueV1Beta2QueueBindingCandidate, mapping KueueCapacityByteMapping, sequence uint64) (KueueCapacityReservationCandidate, error) {
	reject := func() (KueueCapacityReservationCandidate, error) {
		return KueueCapacityReservationCandidate{}, ErrInvalidKueueObservation
	}
	b := source.Binding
	if source.APIVersion != KueueAPIV1Beta2 || !mapping.valid() || sequence == 0 ||
		!validPreviousKueueReservation(b) || !opaqueResourceVersion(b.LocalQueue.ResourceVersion) ||
		!opaqueResourceVersion(b.ClusterQueue.ResourceVersion) {
		return reject()
	}
	var err error
	switch b.Stage {
	case KueueAdmitted:
		_, err = ProjectAdmissionWithoutPlacement(b.Job)
	case KueuePodPlaced:
		_, err = ProjectPlacementWithoutDeviceProof(b.Job)
	default:
		return reject()
	}
	if err != nil {
		return reject()
	}
	relist, err := ProjectRelistSnapshot(b.Job)
	if err != nil || relist.Phase != "NOT_READY" || relist.Stage != b.Stage {
		return reject()
	}
	relist.ReadSequence = sequence
	if _, err := relist.fence(); err != nil {
		return reject()
	}
	// Only the already canonicalized native payload is accepted, not arbitrary
	// JSON with duplicate keys or hidden fields. resourceUsage is the total
	// PodSet charge, NOT per-Pod usage; never multiply it again.
	var assignments []kubePodSetAssignment
	if json.Unmarshal([]byte(b.Job.KueuePodSetAssignmentsJSON), &assignments) != nil || len(assignments) != 1 {
		return reject()
	}
	canonical, err := canonicalReservedAssignments(assignments)
	if err != nil || canonical != b.Job.KueuePodSetAssignmentsJSON {
		return reject()
	}
	a := assignments[0]
	if (a.Count != nil && *a.Count != 1) || a.Flavors[mapping.ResourceName] != mapping.FlavorName {
		return reject()
	}
	raw := a.ResourceUsage[mapping.ResourceName]
	bytes, ok := exactKueueCapacityBytes(raw)
	if !ok {
		return reject()
	}
	return KueueCapacityReservationCandidate{
		Schema: KueueCapacityReservationV1, Mapping: mapping, Source: source,
		PodSet: a.Name, RawQuantity: raw, ReservedBytes: bytes, ReadSequence: sequence,
	}, nil
}

// AdvanceKueueV1Beta2CapacityReservation projects a conclusive read or keeps
// the prior absolute reservation unchanged. Replays never add bytes. Changed
// charge, mapping, generation or identity, UNKNOWN, and stale/contradictory
// reads require a separate authoritative reconciliation; they never return
// budget. ReadSequence must come from CCP, never Kubernetes resourceVersion.
// The prior snapshot must have been authenticated by the caller.
func AdvanceKueueV1Beta2CapacityReservation(prior KueueCapacityReservationCandidate, source KueueV1Beta2QueueBindingCandidate, mapping KueueCapacityByteMapping, sequence uint64) (KueueCapacityReservationCandidate, error) {
	next, err := projectKueueCapacityReservation(source, mapping, sequence)
	if err != nil {
		return prior, err
	}
	if prior == (KueueCapacityReservationCandidate{}) {
		return next, nil
	}
	reconstructed, err := projectKueueCapacityReservation(prior.Source, prior.Mapping, prior.ReadSequence)
	if err != nil || reconstructed != prior {
		return prior, ErrInvalidKueueObservation
	}
	p, n := prior.Source.Binding, next.Source.Binding
	if prior.Mapping != next.Mapping || prior.PodSet != next.PodSet ||
		p.Job.TenantID != n.Job.TenantID || p.Job.WorkloadID != n.Job.WorkloadID ||
		p.Job.DesiredGeneration != n.Job.DesiredGeneration ||
		!sameKubeResourceIdentity(p.Job.Job, n.Job.Job) ||
		!sameKubeResourceIdentity(p.Job.KueueWorkload, n.Job.KueueWorkload) ||
		!sameKubeResourceIdentity(p.LocalQueue, n.LocalQueue) ||
		!sameKubeResourceIdentity(p.ClusterQueue, n.ClusterQueue) {
		return prior, ErrCrossKueueRelist
	}
	if prior.ReservedBytes != next.ReservedBytes ||
		(p.Job.KueueWorkload.ResourceVersion == n.Job.KueueWorkload.ResourceVersion &&
			(p.Job.KueuePodSetAssignmentsJSON != n.Job.KueuePodSetAssignmentsJSON ||
				p.Job.KueueQuotaCondition != n.Job.KueueQuotaCondition ||
				p.Job.KueueAdmissionCondition != n.Job.KueueAdmissionCondition ||
				p.Job.KueueEvictedCondition != n.Job.KueueEvictedCondition ||
				p.Job.KueuePreemptedCondition != n.Job.KueuePreemptedCondition)) {
		return prior, ErrRelistInconclusive
	}
	// Full-source equality handles queue/payload drift not covered by the
	// existing Job relist fence. Exact old replays preserve the latest order.
	if sequence <= prior.ReadSequence {
		next.ReadSequence = prior.ReadSequence
		if next == prior {
			return prior, nil
		}
		return prior, ErrStaleKueueRelist
	}
	oldProjection, err := ProjectRelistSnapshot(p.Job)
	if err != nil {
		return prior, err
	}
	newProjection, err := ProjectRelistSnapshot(n.Job)
	if err != nil {
		return prior, err
	}
	oldProjection.ReadSequence = prior.ReadSequence
	newProjection.ReadSequence = sequence
	oldFence, err := oldProjection.fence()
	if err != nil {
		return prior, err
	}
	if _, err := AdvanceRelistFence(oldFence, newProjection); err != nil {
		return prior, err
	}
	return next, nil
}
