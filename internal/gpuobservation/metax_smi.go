package gpuobservation

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ReportedGPUIdentity is a vendor-qualified native UUID, not a registry key.
// A trusted host/Node binding and independent authority are still required.
type ReportedGPUIdentity struct {
	Vendor string `json:"vendor"`
	UUID   string `json:"uuid"`
}

func reportedGPUIdentity(vendor, uuid string) (ReportedGPUIdentity, error) {
	if !gpuUUID.MatchString(uuid) {
		return ReportedGPUIdentity{}, errors.New("missing or invalid reported GPU UUID")
	}
	return ReportedGPUIdentity{Vendor: vendor, UUID: "GPU-" + strings.ToLower(uuid[4:])}, nil
}

// NVIDIAReportedIdentity retains the vendor namespace of a native SMI reading.
func NVIDIAReportedIdentity(d DeviceObservation) (ReportedGPUIdentity, error) {
	return reportedGPUIdentity("nvidia", d.UUID)
}

// MetaXListDevice contains only fields present in the supported mx-smi -L
// format. Function UNKNOWN is not proof of a whole physical GPU. PF may have
// no UUID. The list's Available marker does not attest health or capacity.
type MetaXListDevice struct {
	Index    uint32 `json:"index"`
	Model    string `json:"model"`
	PCIBDF   string `json:"pci_bdf"`
	Function string `json:"function"`
	UUID     string `json:"uuid,omitempty"`
}

func (d MetaXListDevice) ReportedIdentity() (ReportedGPUIdentity, error) {
	return reportedGPUIdentity("metax", d.UUID)
}

// MetaXListSnapshot is unsigned, local, non-authoritative device enumeration.
// SourceVersion is the reported mx-smi version, not the driver or MACA version.
// Missing memory/NUMA/health is intentionally not inferred from the model.
type MetaXListSnapshot struct {
	SourceVersion string            `json:"source_version"`
	StartedAt     time.Time         `json:"started_at"`
	FinishedAt    time.Time         `json:"finished_at"`
	Devices       []MetaXListDevice `json:"devices"`
}

// Fresh evaluates only the collection interval; it establishes neither
// identity authority nor completeness. At the TTL boundary it is false.
func (s MetaXListSnapshot) Fresh(now time.Time, maxAge time.Duration) bool {
	return !now.IsZero() && maxAge > 0 && !s.StartedAt.IsZero() && !s.FinishedAt.IsZero() &&
		!s.FinishedAt.Before(s.StartedAt) && !s.FinishedAt.After(now) && now.Sub(s.StartedAt) < maxAge
}

// The two versioned formats are documented by MetaX's developer forum
// (2.2.6: thread 210) and C500 driver installation guide 3.9.1 (2.3.1).
// Other versions, unavailable/error rows and unrecognized layouts fail closed.
const metaXModelPattern = `MX[A-Z0-9]{1,31}`
const metaXBDFPattern = `[0-9a-fA-F]{4}:[0-9a-fA-F]{2}:[01][0-9a-fA-F]\.[0-7]`

var metaXListRow = regexp.MustCompile(`^GPU#([0-9]{1,10})[ \t]+(` + metaXModelPattern + `)(?:[ \t]+(PF|VF))?[ \t]+(` + metaXBDFPattern + `)[ \t]+Available(?:[ \t]+\(UUID:[ \t]+(GPU-[0-9a-fA-F-]{36})\))?$`)
var metaXModel = regexp.MustCompile(`^` + metaXModelPattern + `$`)
var metaXBDF = regexp.MustCompile(`^` + metaXBDFPattern + `$`)

// Shared by the parser and the read-only projection; a typed snapshot may
// have been constructed by a caller rather than the validated CLI parser.
func validMetaXListDevices(devices []MetaXListDevice) bool {
	if len(devices) == 0 || len(devices) > maxDevices {
		return false
	}
	indices := make(map[uint32]bool, len(devices))
	bdfs, uuids := make(map[string]bool, len(devices)), make(map[string]bool, len(devices))
	for _, d := range devices {
		if indices[d.Index] || bdfs[d.PCIBDF] || !metaXModel.MatchString(d.Model) || !metaXBDF.MatchString(d.PCIBDF) || d.PCIBDF != strings.ToLower(d.PCIBDF) ||
			(d.Function != "PF" && d.Function != "VF" && d.Function != "UNKNOWN") || (d.UUID == "" && d.Function != "PF") {
			return false
		}
		if d.UUID != "" {
			id, err := d.ReportedIdentity()
			if err != nil || id.UUID != d.UUID || uuids[d.UUID] {
				return false
			}
			uuids[d.UUID] = true
		}
		indices[d.Index], bdfs[d.PCIBDF] = true, true
	}
	return true
}

func parseMetaXSMIList(raw []byte) (string, []MetaXListDevice, error) {
	fail := func() (string, []MetaXListDevice, error) {
		return "", nil, errors.New("invalid or unsupported MetaX list observation")
	}
	if len(raw) == 0 || len(raw) > maxOutputBytes {
		return fail()
	}
	var version string
	var devices []MetaXListDevice
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.Trim(line, " \t\r")
		if line == "" {
			continue
		}
		if version == "" {
			switch line {
			case "mx-smi version: 2.2.6":
				version = "2.2.6"
			case "mx-smi version: 2.3.1":
				version = "2.3.1"
			default:
				return fail()
			}
			continue
		}
		m := metaXListRow.FindStringSubmatch(line)
		if m == nil || len(devices) >= maxDevices {
			return fail()
		}
		index, err := strconv.ParseUint(m[1], 10, 32)
		if err != nil {
			return fail()
		}
		function := m[3]
		if function == "" {
			function = "UNKNOWN"
		}
		bdf := strings.ToLower(m[4])
		var uuid string
		if m[5] != "" {
			id, err := reportedGPUIdentity("metax", m[5])
			if err != nil {
				return fail()
			}
			uuid = id.UUID
		}
		devices = append(devices, MetaXListDevice{Index: uint32(index), Model: m[2], PCIBDF: bdf, Function: function, UUID: uuid})
	}
	if !validMetaXListDevices(devices) {
		return fail()
	}
	sort.Slice(devices, func(i, j int) bool { return devices[i].Index < devices[j].Index })
	return version, devices, nil
}

// CollectMetaXSMIList invokes only the fixed read-only -L command. The path
// comes from trusted deployment configuration, never a tenant request. A
// successful result is not proof of hardware identity, completeness or health.
func CollectMetaXSMIList(ctx context.Context, executable string) (MetaXListSnapshot, error) {
	if ctx == nil || !filepath.IsAbs(executable) || filepath.Clean(executable) != executable {
		return MetaXListSnapshot{}, errors.New("MetaX observer requires context and clean absolute executable path")
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	start := time.Now().UTC()
	cmd := exec.CommandContext(ctx, executable, "-L")
	cmd.WaitDelay = time.Second
	var out, stderr boundedOutput
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		if cause := ctx.Err(); cause != nil {
			return MetaXListSnapshot{}, cause
		}
		return MetaXListSnapshot{}, fmt.Errorf("MetaX list query failed: %w", err)
	}
	finish := time.Now().UTC()
	if err := ctx.Err(); err != nil {
		return MetaXListSnapshot{}, err
	}
	if finish.Before(start) || len(strings.TrimSpace(stderr.buf.String())) != 0 {
		return MetaXListSnapshot{}, errors.New("inconsistent MetaX list query")
	}
	version, devices, err := parseMetaXSMIList(out.buf.Bytes())
	if err != nil {
		return MetaXListSnapshot{}, err
	}
	return MetaXListSnapshot{SourceVersion: version, StartedAt: start, FinishedAt: finish, Devices: devices}, nil
}
