package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

// draHistoryContentDigests hashes typed evidence loaded by the resolver, not
// bytes submitted by the receipt caller. The two independent payload domains
// bind the same trusted route. Structural validation and source authorization
// are separate prerequisites; these digests alone do not establish trust.
// Version 1 preserves all fields, device order and subsecond precision;
// timestamps are normalized to UTC without truncation.
func draHistoryContentDigests(scope DRAHistoryScope, pin provider.KueuePreDeleteDRASnapshot, queue provider.KueueQueueBindingEvidence, ops postgres.HistoricalReleaseOperations) ([2]string, error) {
	var zero [2]string
	pin.ObservedAt = pin.ObservedAt.UTC()
	ops.Create.LeaseExpiresAt = ops.Create.LeaseExpiresAt.UTC()
	ops.Delete.LeaseExpiresAt = ops.Delete.LeaseExpiresAt.UTC()
	ops.Absence.Observation.ObservedAt = ops.Absence.Observation.ObservedAt.UTC()
	collector, err := json.Marshal(struct {
		Scope    DRAHistoryScope
		Snapshot provider.KueuePreDeleteDRASnapshot
		Queue    provider.KueueQueueBindingEvidence
	}{scope, pin, queue})
	if err != nil {
		return zero, err
	}
	observer, err := json.Marshal(struct {
		Scope      DRAHistoryScope
		Operations postgres.HistoricalReleaseOperations
	}{scope, ops})
	if err != nil {
		return zero, err
	}
	return [2]string{
		draHistoryPayloadDigest("CCP:DRA:CollectorEvidence:v1\n", collector),
		draHistoryPayloadDigest("CCP:DRA:ProviderEvidence:v1\n", observer),
	}, nil
}

func draHistoryPayloadDigest(domain string, data []byte) string {
	sum := sha256.Sum256(append([]byte(domain), data...))
	return "sha256:" + hex.EncodeToString(sum[:])
}
