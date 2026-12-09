package gpuobservation

import (
	"errors"
	"sort"
	"time"
)

const CapabilityObservationV0 = "ccp-accelerator-capability-observation-v0"

// AcceleratorCapabilityObservation is a read-only, unsigned local projection,
// not a registered Accelerator revision. The caller must establish host,
// tenant and Node scope independently before serving it. It must not be used
// to authorize placement, allocation, release, health or runtime compatibility.
// Source describes the collector format, not whether a fixture or real device
// produced it. Neither source nor freshness establishes hardware verification.
type AcceleratorCapabilityObservation struct {
	Schema        string             `json:"schema"`
	Authority     string             `json:"authority"`
	Vendor        string             `json:"vendor"`
	Source        string             `json:"source"`
	SourceVersion string             `json:"source_version,omitempty"`
	StartedAt     time.Time          `json:"started_at"`
	FinishedAt    time.Time          `json:"finished_at"`
	ExpiresAt     time.Time          `json:"expires_at"`
	Devices       []DeviceCapability `json:"devices"`
}

// DeviceCapability retains only reported static attributes. Unknown fields
// are absent; a PF without UUID has no reported identity. Memory is the
// reported total framebuffer size, not allocatable or guaranteed HBM. JSON
// uses a decimal string so browser clients do not round uint64 byte counts.
type DeviceCapability struct {
	Identity         *ReportedGPUIdentity `json:"identity,omitempty"`
	Model            string               `json:"model,omitempty"`
	DriverVersion    string               `json:"driver_version,omitempty"`
	PCIBDF           string               `json:"pci_bdf,omitempty"`
	Function         string               `json:"function,omitempty"`
	TotalMemoryBytes *uint64              `json:"total_memory_bytes,omitempty,string"`
}

// ProjectNVMLCapabilities reuses the independent expected-UUID comparison.
// Any difference or invalid interval rejects the whole projection. UUIDs
// must have been independently bound to the same host by the caller.
func ProjectNVMLCapabilities(now time.Time, maxAge time.Duration, expected []string, s NVMLSnapshot) (AcceleratorCapabilityObservation, error) {
	matched, err := CompareDeclaredNVMLUUIDs(now, expected, s, maxAge)
	if err != nil || len(matched.Missing) != 0 || len(matched.Unexpected) != 0 {
		return AcceleratorCapabilityObservation{}, errors.New("unproven NVIDIA capability observation")
	}
	out := newCapabilityObservation("nvidia", "nvml", "", s.StartedAt, s.FinishedAt, maxAge)
	for _, d := range s.Devices {
		id := ReportedGPUIdentity{Vendor: "nvidia", UUID: d.UUID}
		total := d.TotalBytes
		out.Devices = append(out.Devices, DeviceCapability{Identity: &id, TotalMemoryBytes: &total})
	}
	sort.Slice(out.Devices, func(i, j int) bool { return out.Devices[i].Identity.UUID < out.Devices[j].Identity.UUID })
	return out, nil
}

// ProjectMetaXCapabilities preserves list-only observations; no model-based
// memory, driver, NUMA, or physical-device classification is inferred. The
// same row validation as the CLI parser is applied at this typed boundary.
func ProjectMetaXCapabilities(now time.Time, maxAge time.Duration, s MetaXListSnapshot) (AcceleratorCapabilityObservation, error) {
	if maxAge > 30*time.Second || !s.Fresh(now, maxAge) || !validMetaXListDevices(s.Devices) ||
		(s.SourceVersion != "2.2.6" && s.SourceVersion != "2.3.1") {
		return AcceleratorCapabilityObservation{}, errors.New("unproven MetaX capability observation")
	}
	out := newCapabilityObservation("metax", "mx-smi/-L", s.SourceVersion, s.StartedAt, s.FinishedAt, maxAge)
	devices := append([]MetaXListDevice(nil), s.Devices...)
	sort.Slice(devices, func(i, j int) bool { return devices[i].Index < devices[j].Index })
	for _, d := range devices {
		capability := DeviceCapability{Model: d.Model, PCIBDF: d.PCIBDF, Function: d.Function}
		if d.UUID != "" {
			id := ReportedGPUIdentity{Vendor: "metax", UUID: d.UUID}
			capability.Identity = &id
		}
		out.Devices = append(out.Devices, capability)
	}
	return out, nil
}

func newCapabilityObservation(vendor, source, version string, start, finish time.Time, ttl time.Duration) AcceleratorCapabilityObservation {
	return AcceleratorCapabilityObservation{
		Schema: CapabilityObservationV0, Authority: "UNSIGNED_LOCAL", Vendor: vendor, Source: source, SourceVersion: version,
		StartedAt: start.UTC(), FinishedAt: finish.UTC(), ExpiresAt: start.Add(ttl).UTC(),
	}
}
