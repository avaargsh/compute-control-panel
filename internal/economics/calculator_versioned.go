package economics

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"
	"unicode/utf8"
)

// DocumentedCalculationVersion identifies the canonical JSON contract in
// WORKLOAD-COST-CALCULATION-V1.md, section 5.1. CalculationVersion remains
// the historical Go digest format. Selecting a version does not post cost.
const DocumentedCalculationVersion = "cost-v1"

var ErrUnsupportedCalculationVersion = errors.New("unsupported calculation version")

// CalculateVersioned selects a digest format explicitly, without changing
// existing Calculate callers or their posting identities. The documented v1
// format does not bind device-evidence identity; it is restricted to plain
// allocation-boundary inputs. No persisted identity migration is performed.
func CalculateVersioned(usage UsageInterval, rates []ProviderRateCard, version string) (CalculationResult, error) {
	switch version {
	case CalculationVersion:
		return Calculate(usage, rates)
	case DocumentedCalculationVersion:
		if usage.AttributionMethod != "ALLOCATION_BOUNDARY" || usage.EvidenceSetID != "" || usage.EvidenceDigest != "" || usage.CapabilityProfileID != "" {
			return CalculationResult{}, fmt.Errorf("%w: cost-v1 cannot encode device evidence identity", ErrInvalidUsage)
		}
		result, err := calculateWithDigest(usage, rates, documentedCostDigest)
		if err != nil {
			return CalculationResult{}, err
		}
		// The documented digest treats equivalent decimal spellings as one
		// identity. Return the same canonical rate in the candidate segment
		// so exact replay is stable without changing legacy Calculate output.
		// Every selected rate covers one contiguous effective interval. The
		// shared calculator already rejects gaps and overlapping rate cards;
		// two priced segments with one ID/version therefore represent distinct
		// effective windows under an allegedly immutable rate identity.
		type rateIdentity struct {
			id      string
			version int
		}
		seen := make(map[rateIdentity]struct{}, len(result.Segments))
		for i := range result.Segments {
			segment := &result.Segments[i]
			key := rateIdentity{segment.RateCardID, segment.RateCardVersion}
			if _, exists := seen[key]; exists {
				return CalculationResult{}, fmt.Errorf("%w: rate ID/version covers conflicting effective windows", ErrInvalidRate)
			}
			seen[key] = struct{}{}
			rate, err := canonicalDecimal(segment.RateAmount)
			if err != nil {
				return CalculationResult{}, fmt.Errorf("canonicalize cost-v1 segment rate: %w", err)
			}
			segment.RateAmount = rate
		}
		return result, nil
	default:
		return CalculationResult{}, ErrUnsupportedCalculationVersion
	}
}

func costV1Instant(t time.Time) (string, error) {
	if !validCanonicalCostInstant(t) || t.UTC().Year() < 1 {
		return "", errors.New("invalid canonical timestamp")
	}
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z"), nil
}

func documentedCostDigest(u UsageInterval, r ProviderRateCard, start, end string) (string, error) {
	var generation, pool, effectiveTo any
	if u.AllocationGeneration != 0 {
		generation = u.AllocationGeneration
	}
	if r.PoolID != "" {
		pool = r.PoolID
	}
	if r.EffectiveTo != nil {
		v, err := costV1Instant(*r.EffectiveTo)
		if err != nil {
			return "", err
		}
		effectiveTo = v
	}
	from, err := costV1Instant(r.EffectiveFrom)
	if err != nil {
		return "", err
	}
	windowStart, err := costV1Instant(u.Start)
	if err != nil {
		return "", err
	}
	windowEnd, err := costV1Instant(u.End)
	if err != nil {
		return "", err
	}
	segmentTime := func(s string) (string, error) {
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return "", err
		}
		return costV1Instant(t)
	}
	segmentStart, err := segmentTime(start)
	if err != nil {
		return "", err
	}
	segmentEnd, err := segmentTime(end)
	if err != nil {
		return "", err
	}
	rate, err := canonicalDecimal(r.RateAmount)
	if err != nil {
		return "", err
	}
	sources := append([]string(nil), u.SourceEventIDs...)
	sort.Strings(sources)
	input := map[string]any{
		"schemaVersion":      "compute.economics.calculation-input.v1",
		"calculationVersion": DocumentedCalculationVersion,
		"usage": map[string]any{
			"usageIntervalId": u.UsageIntervalID, "tenantId": u.TenantID, "projectId": u.ProjectID,
			"workloadId": u.WorkloadID, "allocationId": u.AllocationID, "allocationGeneration": generation,
			"providerId": u.ProviderID, "poolId": u.PoolID, "profileId": u.ProfileID,
			"gpuCount": u.GPUCount, "unit": u.Unit, "resourceClass": u.ResourceClass, "gpuModel": u.GPUModel,
			"meteringPolicyVersion": u.MeteringPolicyVersion, "quality": u.Quality, "attributionMethod": u.AttributionMethod,
			"sourceCoverage": "1", "sourceEventIds": sources, "windowStart": windowStart, "windowEnd": windowEnd,
		},
		"segment": map[string]any{"start": segmentStart, "end": segmentEnd},
		"rate": map[string]any{
			"rateCardId": r.RateCardID, "version": r.Version, "providerId": r.ProviderID, "poolId": pool,
			"profileId": r.ProfileID, "rateBasis": r.RateBasis, "unit": r.Unit, "rateAmount": rate,
			"currency": r.Currency, "currencyMinorUnit": r.CurrencyMinorUnit, "currencyMetadataVersion": r.CurrencyMetadataVersion,
			"sourceRef": r.SourceRef, "effectiveFrom": from, "effectiveTo": effectiveTo,
		},
	}
	encoded, err := encodeCostV1JSON(input)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// Map keys are fixed ASCII schema names. Reject invalid UTF-8 rather than
// letting JSON serialization silently replace data. Go sorts string map keys.
func validCostV1Text(v any) bool {
	switch v := v.(type) {
	case string:
		return utf8.ValidString(v)
	case []string:
		for _, s := range v {
			if !utf8.ValidString(s) {
				return false
			}
		}
	case map[string]any:
		for _, value := range v {
			if !validCostV1Text(value) {
				return false
			}
		}
	}
	return true
}

func encodeCostV1JSON(input map[string]any) ([]byte, error) {
	if !validCostV1Text(input) {
		return nil, errors.New("invalid UTF-8 in cost input")
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(input); err != nil {
		return nil, err
	}
	// encoding/json still escapes U+2028 and U+2029. Restore those code
	// points to match ensure_ascii=False, preserving escaped backslashes.
	src := bytes.TrimSuffix(b.Bytes(), []byte{'\n'})
	out := make([]byte, 0, len(src))
	for i := 0; i < len(src); i++ {
		if src[i] == '\\' && i+1 < len(src) {
			if bytes.HasPrefix(src[i:], []byte(`\u2028`)) {
				out = append(out, "\u2028"...)
				i += 5
				continue
			}
			if bytes.HasPrefix(src[i:], []byte(`\u2029`)) {
				out = append(out, "\u2029"...)
				i += 5
				continue
			}
			out = append(out, src[i], src[i+1])
			i++
			continue
		}
		out = append(out, src[i])
	}
	return out, nil
}
