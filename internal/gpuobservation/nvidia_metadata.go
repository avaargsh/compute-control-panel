package gpuobservation

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var nvidiaMetadataBDF = regexp.MustCompile(`^(?:0000)?([0-9a-fA-F]{4}:[0-9a-fA-F]{2}:[01][0-9a-fA-F]\.[0-7])$`)
var nvidiaDriverVersion = regexp.MustCompile(`^[0-9]{1,8}(\.[0-9]{1,8}){1,3}$`)

// CollectNVIDIAMetadataCapabilities uses a fixed read-only SMI query and the
// independently expected native UUID set. Like other local collectors, this
// does not authenticate the host or establish hardware verification. The
// operator must supply the trusted executable and its host binding. Keep
// this separate from the NVML memory projection: source intervals differ.
func CollectNVIDIAMetadataCapabilities(ctx context.Context, executable string, expected []string, maxAge time.Duration) (AcceleratorCapabilityObservation, error) {
	if ctx == nil || !filepath.IsAbs(executable) || filepath.Clean(executable) != executable || maxAge <= 0 || maxAge > 30*time.Second {
		return AcceleratorCapabilityObservation{}, errors.New("invalid NVIDIA metadata collection configuration")
	}
	if _, err := expectedGPUUUIDSet(expected); err != nil {
		return AcceleratorCapabilityObservation{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, min(queryTimeout, maxAge))
	defer cancel()
	start := time.Now().UTC()
	cmd := exec.CommandContext(ctx, executable, "--query-gpu=uuid,pci.bus_id,name,driver_version", "--format=csv,noheader,nounits")
	cmd.WaitDelay = time.Second
	var out, stderr boundedOutput
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		if cause := ctx.Err(); cause != nil {
			return AcceleratorCapabilityObservation{}, cause
		}
		return AcceleratorCapabilityObservation{}, errors.New("NVIDIA metadata query failed")
	}
	finish := time.Now().UTC()
	if len(strings.TrimSpace(stderr.buf.String())) != 0 {
		return AcceleratorCapabilityObservation{}, errors.New("inconsistent NVIDIA metadata query")
	}
	result, err := projectNVIDIAMetadata(finish, maxAge, expected, start, finish, out.buf.Bytes())
	if cause := ctx.Err(); cause != nil {
		return AcceleratorCapabilityObservation{}, cause
	}
	if err != nil {
		return AcceleratorCapabilityObservation{}, err
	}
	if !time.Now().Before(result.ExpiresAt) {
		return AcceleratorCapabilityObservation{}, errors.New("expired NVIDIA metadata observation")
	}
	return result, nil
}

func projectNVIDIAMetadata(now time.Time, maxAge time.Duration, expected []string, start, finish time.Time, raw []byte) (AcceleratorCapabilityObservation, error) {
	fail := func() (AcceleratorCapabilityObservation, error) {
		return AcceleratorCapabilityObservation{}, errors.New("unproven NVIDIA metadata observation")
	}
	want, err := expectedGPUUUIDSet(expected)
	if err != nil || now.IsZero() || maxAge <= 0 || maxAge > 30*time.Second || start.IsZero() || finish.IsZero() || finish.Before(start) || finish.After(now) || !now.Before(start.Add(maxAge)) || len(raw) == 0 || len(raw) > maxOutputBytes {
		return fail()
	}
	reader := csv.NewReader(bytes.NewReader(raw))
	reader.FieldsPerRecord = 4
	reader.TrimLeadingSpace = true
	bdfs := make(map[string]bool, len(want))
	var driver string
	out := newCapabilityObservation("nvidia", "nvidia-smi/metadata", "", start, finish, maxAge)
	for {
		fields, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil || len(out.Devices) >= maxDevices {
			return fail()
		}
		id, err := reportedGPUIdentity("nvidia", strings.TrimSpace(fields[0]))
		if err != nil || !want[id.UUID] {
			return fail()
		}
		delete(want, id.UUID)
		bdf := nvidiaMetadataBDF.FindStringSubmatch(strings.TrimSpace(fields[1]))
		model, version := strings.TrimSpace(fields[2]), strings.TrimSpace(fields[3])
		if bdf == nil || !validNVIDIAModel(model) || !nvidiaDriverVersion.MatchString(version) || (driver != "" && driver != version) {
			return fail()
		}
		canonicalBDF := strings.ToLower(bdf[1])
		if bdfs[canonicalBDF] {
			return fail()
		}
		bdfs[canonicalBDF], driver = true, version
		out.Devices = append(out.Devices, DeviceCapability{Identity: &id, Model: model, PCIBDF: canonicalBDF, DriverVersion: version})
	}
	if len(want) != 0 || len(out.Devices) == 0 {
		return fail()
	}
	sort.Slice(out.Devices, func(i, j int) bool { return out.Devices[i].Identity.UUID < out.Devices[j].Identity.UUID })
	return out, nil
}

func validNVIDIAModel(model string) bool {
	if len(model) == 0 || len(model) > 256 || !utf8.ValidString(model) || strings.EqualFold(model, "[N/A]") || strings.EqualFold(model, "N/A") || strings.EqualFold(model, "unknown") || strings.EqualFold(model, "not supported") || strings.EqualFold(model, "[not supported]") {
		return false
	}
	for _, r := range model {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}
