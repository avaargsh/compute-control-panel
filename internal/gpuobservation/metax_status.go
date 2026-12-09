package gpuobservation

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// MetaXStatusDevice reports framebuffer quantities at a host-local PCI
// locator. The default status table has no UUID, so this is not a device
// identity or an independently matched inventory. No health inference.
type MetaXStatusDevice struct {
	Index      uint32 `json:"index"`
	PCIBDF     string `json:"pci_bdf"`
	TotalBytes uint64 `json:"total_memory_bytes,string"`
	UsedBytes  uint64 `json:"used_memory_bytes,string"`
}

// MetaXStatusSnapshot retains a separate status collection interval. MACA
// version describes the collector's runtime environment, not compatibility
// certification or necessarily the host SDK. Unknown MACA is omitted.
type MetaXStatusSnapshot struct {
	SourceVersion string              `json:"source_version"`
	DriverVersion string              `json:"driver_version"`
	MACAVersion   string              `json:"maca_version,omitempty"`
	StartedAt     time.Time           `json:"started_at"`
	FinishedAt    time.Time           `json:"finished_at"`
	Devices       []MetaXStatusDevice `json:"devices"`
}

var metaXStatusDriver = regexp.MustCompile(`^\| MX-SMI (2\.2\.6|2\.3\.1) Kernel Mode Driver Version: ([0-9]{1,8}(?:\.[0-9]{1,8}){1,3}) \|$`)
var metaXStatusMACA = regexp.MustCompile(`^\| MACA Version: (unknown|[0-9]{1,8}(?:\.[0-9]{1,8}){1,4}) BIOS Version: (?:unknown|[0-9]{1,8}(?:\.[0-9]{1,8}){1,4}) \|$`)
var metaXStatusCount = regexp.MustCompile(`^Attached GPUs : ([0-9]{1,10})$`)
var metaXStatusMemory = regexp.MustCompile(`^([0-9]{1,20})/([0-9]{1,20}) MiB$`)
var metaXStatusBoard = regexp.MustCompile(`^([0-9]{1,10}) MetaX [A-Za-z0-9-]{1,32}(?: (?:On|Off|N/A))?$`)
var metaXStatusGPU = regexp.MustCompile(`^[0-9]{1,10} (?:On|Off|N/A)$`)
var metaXStatusBorder = regexp.MustCompile(`^\+[-+]+\+$`)
var metaXStatusHeaderBorder = regexp.MustCompile(`^[|+][-+]+[|+]$`)
var metaXStatusDivider = regexp.MustCompile(`^\|[=+]+\|$`)

// parseMetaXStatus supports the distinct default-table layouts published in
// MetaX forum threads 522 (2.2.6) and 580 (2.3.1). Reject incomplete or
// ambiguous device tables, unsupported versions and non-MiB quantities.
// Process rows are deliberately not parsed or retained; the device table
// must end at the explicit Process heading.
func parseMetaXStatus(raw []byte) (MetaXStatusSnapshot, error) {
	fail := func() (MetaXStatusSnapshot, error) {
		return MetaXStatusSnapshot{}, errors.New("invalid or unsupported MetaX status observation")
	}
	if len(raw) == 0 || len(raw) > maxOutputBytes {
		return fail()
	}
	lines := make([]string, 0)
	for _, line := range strings.Split(string(raw), "\n") {
		if s := strings.Join(strings.Fields(line), " "); s != "" {
			lines = append(lines, s)
		}
	}
	if len(lines) < 12 {
		return fail()
	}
	version, ok := strings.CutPrefix(lines[0], "mx-smi version: ")
	if !ok {
		return fail()
	}
	if version != "2.2.6" && version != "2.3.1" {
		return fail()
	}
	if lines[1] != "=================== MetaX System Management Interface Log ===================" || !strings.HasPrefix(lines[2], "Timestamp : ") {
		return fail()
	}
	count := metaXStatusCount.FindStringSubmatch(lines[3])
	if count == nil {
		return fail()
	}
	n, err := strconv.ParseUint(count[1], 10, 32)
	if err != nil || n == 0 || n > maxDevices {
		return fail()
	}
	driver, maca := metaXStatusDriver.FindStringSubmatch(lines[5]), metaXStatusMACA.FindStringSubmatch(lines[6])
	if !metaXStatusBorder.MatchString(lines[4]) || driver == nil || driver[1] != version || maca == nil {
		return fail()
	}
	// In published tables the header separator may use either + or | at its
	// edges. It is only accepted in this exact structural position.
	if !metaXStatusHeaderBorder.MatchString(lines[7]) {
		return fail()
	}
	headerA, headerB := "| GPU NAME Persistence-M | Bus-id | GPU-Util sGPU-M |", "| Temp Pwr:Usage/Cap Perf | Memory-Usage | GPU-State |"
	columns, bdfCol, memCol := 3, 1, 1
	if version == "2.3.1" {
		headerA, headerB = "| Board Name | GPU Persist-M | Bus-id | GPU-Util sGPU-M |", "| Pwr:Usage/Cap | Temp Perf | Memory-Usage | GPU-State |"
		columns, bdfCol, memCol = 4, 2, 2
	}
	if lines[8] != headerA || lines[9] != headerB || !metaXStatusDivider.MatchString(lines[10]) {
		return fail()
	}
	result := MetaXStatusSnapshot{SourceVersion: version, DriverVersion: driver[2], MACAVersion: maca[1]}
	if result.MACAVersion == "unknown" {
		result.MACAVersion = ""
	}
	bdfs := make(map[string]bool)
	indices := make(map[uint32]bool)
	cells := func(line string) []string {
		if !strings.HasPrefix(line, "| ") || !strings.HasSuffix(line, " |") {
			return nil
		}
		fields := strings.Split(line[1:len(line)-1], "|")
		for i := range fields {
			fields[i] = strings.TrimSpace(fields[i])
		}
		return fields
	}
	i := 11
	for uint64(len(result.Devices)) < n {
		if i+2 >= len(lines) {
			return fail()
		}
		a, b := cells(lines[i]), cells(lines[i+1])
		if len(a) != columns || len(b) != columns || !metaXStatusBorder.MatchString(lines[i+2]) {
			return fail()
		}
		board := metaXStatusBoard.FindStringSubmatch(a[0])
		if board == nil || version == "2.3.1" && !metaXStatusGPU.MatchString(a[1]) {
			return fail()
		}
		index, e := strconv.ParseUint(board[1], 10, 32)
		bdf := strings.ToLower(a[bdfCol])
		memory := metaXStatusMemory.FindStringSubmatch(b[memCol])
		if e != nil || indices[uint32(index)] || !metaXBDF.MatchString(bdf) || bdfs[bdf] || memory == nil || b[columns-1] != "Available" {
			return fail()
		}
		used, ue := strconv.ParseUint(memory[1], 10, 64)
		total, te := strconv.ParseUint(memory[2], 10, 64)
		if ue != nil || te != nil || total == 0 || total > ^uint64(0)/(1<<20) || used > total {
			return fail()
		}
		indices[uint32(index)], bdfs[bdf] = true, true
		result.Devices = append(result.Devices, MetaXStatusDevice{Index: uint32(index), PCIBDF: bdf, TotalBytes: total << 20, UsedBytes: used << 20})
		i += 3
	}
	if i < len(lines) && metaXStatusBorder.MatchString(lines[i]) {
		i++
	}
	if i >= len(lines) || lines[i] != "| Process: |" {
		return fail()
	}
	sort.Slice(result.Devices, func(i, j int) bool { return result.Devices[i].Index < result.Devices[j].Index })
	return result, nil
}

// CollectMetaXSMIStatus invokes the fixed, no-argument read-only status query.
// Caller-supplied executable is trusted local operator configuration. Do not
// correlate this snapshot with list UUIDs without an independent bracket.
func CollectMetaXSMIStatus(ctx context.Context, executable string) (MetaXStatusSnapshot, error) {
	if ctx == nil || !filepath.IsAbs(executable) || filepath.Clean(executable) != executable {
		return MetaXStatusSnapshot{}, errors.New("MetaX status requires context and clean absolute executable path")
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	start := time.Now().UTC()
	cmd := exec.CommandContext(ctx, executable)
	cmd.WaitDelay = time.Second
	var out, stderr boundedOutput
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		if cause := ctx.Err(); cause != nil {
			return MetaXStatusSnapshot{}, cause
		}
		return MetaXStatusSnapshot{}, errors.New("MetaX status query failed")
	}
	finish := time.Now().UTC()
	if err := ctx.Err(); err != nil {
		return MetaXStatusSnapshot{}, err
	}
	if finish.Before(start) || len(strings.TrimSpace(stderr.buf.String())) != 0 {
		return MetaXStatusSnapshot{}, errors.New("inconsistent MetaX status query")
	}
	result, err := parseMetaXStatus(out.buf.Bytes())
	if err != nil {
		return MetaXStatusSnapshot{}, err
	}
	if err := ctx.Err(); err != nil {
		return MetaXStatusSnapshot{}, err
	}
	result.StartedAt, result.FinishedAt = start, finish
	return result, nil
}
