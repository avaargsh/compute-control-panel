package gpuobservation

import (
	"errors"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	DCGMTelemetrySchemaV1    = "ccp-gpu-dcgm-normalized-v1"
	DCGMUnattributedWholeGPU = "unattributed-whole-gpu"
)

// DCGMMetricSample is a selected, already parsed exposition sample.
// Value preserves the raw decimal token; Type is the declared metric kind.
type DCGMMetricSample struct{ Name, Type, Value string }

// DCGMWholeGPUScrape is narrowed by the trusted caller to one physical GPU,
// one collector and one observation instant. The caller must authenticate the
// source, exact exporter version, clock, UUID and scope, excluding MIG,
// workload-attributed series and per-link series. UUID alone does not prove
// whole-GPU scope; this normalizer is not a Prometheus parser or authenticator.
type DCGMWholeGPUScrape struct {
	CollectorID, CollectorVersion, DeviceUUID, Scope string
	DriverVersionLabel, DriverVersion                string
	ObservedAt                                       time.Time
	Samples                                          []DCGMMetricSample
}

type DCGMNormalizedMetric struct {
	Name, Type, Unit, Value string // exact normalized decimal; not float64
	Raw                     DCGMMetricSample
}

// DCGMNormalizedObservation is unsigned telemetry with provenance, not a
// hardware inventory, a capacity ledger, a health or release decision.
type DCGMNormalizedObservation struct {
	SchemaVersion, Vendor, CollectorID, CollectorVersion, DeviceUUID, Scope string
	DriverVersionLabel, DriverVersion                                       string
	ObservedAt                                                              time.Time
	Metrics                                                                 []DCGMNormalizedMetric
}

type dcgmMetricRule struct {
	legacy, modern, name, kind, unit string
	legacyMultiply, legacyDivide     int64
	integral                         bool
}

// Only the tagged 4.8.4 and 4.9.0 default collector contracts are supported.
// Names and units are taken from their respective etc/default-counters.csv.
// Do not fall back by metric prefix or version range.
var dcgmMetricRules = [...]dcgmMetricRule{
	{"DCGM_FI_DEV_GPU_UTIL", "DCGM_FI_DEV_GPU_UTIL_RATIO", "ccp_gpu_utilization_ratio", "gauge", "ratio", 1, 100, false},
	{"DCGM_FI_DEV_FB_USED", "DCGM_FI_DEV_FB_USED_BYTES", "ccp_gpu_memory_used_bytes", "gauge", "bytes", 1 << 20, 1, true},
	{"", "DCGM_FI_DEV_FB_CAPACITY_BYTES", "ccp_gpu_memory_total_bytes", "gauge", "bytes", 1, 1, true},
	{"DCGM_FI_DEV_SM_CLOCK", "DCGM_FI_DEV_SM_CLOCK_HERTZ", "ccp_gpu_sm_clock_hertz", "gauge", "hertz", 1000000, 1, true},
	{"DCGM_FI_DEV_MEM_CLOCK", "DCGM_FI_DEV_MEMORY_CLOCK_HERTZ", "ccp_gpu_memory_clock_hertz", "gauge", "hertz", 1000000, 1, true},
	{"DCGM_FI_DEV_GPU_TEMP", "DCGM_FI_DEV_GPU_TEMP_CELSIUS", "ccp_gpu_temperature_celsius", "gauge", "celsius", 1, 1, false},
	{"DCGM_FI_DEV_POWER_USAGE", "DCGM_FI_DEV_BOARD_POWER_WATTS", "ccp_gpu_power_watts", "gauge", "watts", 1, 1, false},
	{"DCGM_FI_DEV_TOTAL_ENERGY_CONSUMPTION", "DCGM_FI_DEV_GPU_ENERGY_JOULES_TOTAL", "ccp_gpu_energy_joules_total", "counter", "joules", 1, 1000, false},
	{"DCGM_FI_DEV_NVLINK_BANDWIDTH_TOTAL", "DCGM_FI_DEV_NVLINK_THROUGHPUT_BYTES_PER_SECOND", "ccp_gpu_nvlink_throughput_bytes_per_second", "gauge", "bytes_per_second", 1000000, 1, false},
}

var dcgmDecimal = regexp.MustCompile(`^(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]{1,2})?$`)

func dcgmSourceID(s string) bool {
	return s != "" && len(s) <= 253 && utf8.ValidString(s) && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) == -1
}

func dcgmDecimalValue(raw string) (*big.Rat, bool) {
	// Strictly bound length and powers before parsing. No NaN, Inf, negative,
	// rational syntax, hexadecimal or unbounded exponent is accepted.
	if len(raw) == 0 || len(raw) > 32 || !dcgmDecimal.MatchString(raw) {
		return nil, false
	}
	if i := strings.IndexAny(raw, "eE"); i >= 0 {
		exp, err := strconv.Atoi(raw[i+1:])
		if err != nil || exp < -18 || exp > 18 {
			return nil, false
		}
	}
	v, ok := new(big.Rat).SetString(raw)
	// Conservatively refuse every raw value at or above DCGM_FP64_BLANK
	// (2^47), also excluding the larger INT64 blank range. Very large
	// legitimate counters may be unrepresentable in this candidate.
	if !ok || v.Sign() < 0 || v.Cmp(big.NewRat(1<<47, 1)) >= 0 {
		return nil, false
	}
	return v, true
}

func dcgmCanonicalDecimal(v *big.Rat) string {
	// The input bounds plus the largest decimal divisor (1000) guarantee
	// at most 53 decimal places. No binary floating conversion or rounding
	// of an accepted decimal is needed.
	return strings.TrimRight(strings.TrimRight(v.FloatString(64), "0"), ".")
}

// NormalizeDCGMWholeGPU converts a bounded selected sample set atomically.
// Absence stays absent; duplicate/unknown names, wrong version, type or scope,
// stale/future timestamps and unsupported values reject the entire result.
// At exact maxAge the observation is expired, not current.
// No summing, cumulative deltas, cross-collector merge or capacity inference.
func NormalizeDCGMWholeGPU(s DCGMWholeGPUScrape, now time.Time, maxAge time.Duration) (DCGMNormalizedObservation, error) {
	fail := func() (DCGMNormalizedObservation, error) {
		return DCGMNormalizedObservation{}, errors.New("unproven DCGM telemetry normalization")
	}
	if (s.CollectorVersion != "4.8.4" && s.CollectorVersion != "4.9.0") ||
		s.Scope != DCGMUnattributedWholeGPU || !dcgmSourceID(s.CollectorID) || !gpuUUID.MatchString(s.DeviceUUID) ||
		now.IsZero() || s.ObservedAt.IsZero() || maxAge <= 0 || s.ObservedAt.After(now) || now.Sub(s.ObservedAt) >= maxAge ||
		len(s.Samples) == 0 || len(s.Samples) > len(dcgmMetricRules) {
		return fail()
	}
	expectedDriverLabel := "DCGM_FI_DRIVER_VERSION"
	if s.CollectorVersion == "4.9.0" {
		expectedDriverLabel = "DCGM_FI_SYSTEM_DRIVER_VERSION"
	}
	if (s.DriverVersionLabel != "" || s.DriverVersion != "") && (s.DriverVersionLabel != expectedDriverLabel || !dcgmSourceID(s.DriverVersion)) {
		return fail()
	}
	out := DCGMNormalizedObservation{
		SchemaVersion: DCGMTelemetrySchemaV1, Vendor: "nvidia", CollectorID: s.CollectorID, CollectorVersion: s.CollectorVersion,
		DeviceUUID: "GPU-" + strings.ToLower(s.DeviceUUID[4:]), Scope: s.Scope, DriverVersionLabel: s.DriverVersionLabel, DriverVersion: s.DriverVersion,
		ObservedAt: s.ObservedAt.UTC(),
	}
	seen := map[string]bool{}
	var used, total *big.Rat
	for _, sample := range s.Samples {
		var rule *dcgmMetricRule
		for i := range dcgmMetricRules {
			r := &dcgmMetricRules[i]
			name := r.legacy
			if s.CollectorVersion == "4.9.0" {
				name = r.modern
			}
			if name != "" && sample.Name == name {
				rule = r
				break
			}
		}
		if rule == nil || sample.Type != rule.kind || seen[rule.name] {
			return fail()
		}
		v, ok := dcgmDecimalValue(sample.Value)
		if !ok {
			return fail()
		}
		if s.CollectorVersion == "4.8.4" {
			v.Mul(v, big.NewRat(rule.legacyMultiply, rule.legacyDivide))
		}
		if rule.integral && (!v.IsInt() || !v.Num().IsInt64()) {
			return fail()
		}
		switch rule.name {
		case "ccp_gpu_utilization_ratio":
			if v.Cmp(big.NewRat(1, 1)) > 0 {
				return fail()
			}
		case "ccp_gpu_memory_used_bytes":
			used = v
		case "ccp_gpu_memory_total_bytes":
			if v.Sign() == 0 {
				return fail()
			}
			total = v
		}
		seen[rule.name] = true
		out.Metrics = append(out.Metrics, DCGMNormalizedMetric{Name: rule.name, Type: rule.kind, Unit: rule.unit, Value: dcgmCanonicalDecimal(v), Raw: sample})
	}
	if used != nil && total != nil && used.Cmp(total) > 0 {
		return fail()
	}
	sort.Slice(out.Metrics, func(i, j int) bool { return out.Metrics[i].Name < out.Metrics[j].Name })
	return out, nil
}
