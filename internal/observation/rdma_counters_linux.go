package observation

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"syscall"
	"time"
)

// RDMACounterWindow is two local, non-atomic sysfs reads of a bounded set
// of standard RDMA counters. It is not a hardware sample clock, benchmark,
// congestion percentage, host attestation or measure of available capacity.
type RDMACounterWindow struct {
	Source                       string                  `json:"source"`
	RequestedIntervalNanoseconds int64                   `json:"requested_interval_nanoseconds"`
	StartedAt                    time.Time               `json:"started_at"`
	FinishedAt                   time.Time               `json:"finished_at"`
	RDMAClassPresent             bool                    `json:"rdma_class_present"`
	Ports                        []RDMAPortCounterWindow `json:"ports"`
}

type RDMAPortCounterWindow struct {
	HCA      string                `json:"hca"`
	Port     uint32                `json:"port"`
	NodeGUID string                `json:"node_guid"`
	Status   string                `json:"status"`
	Before   RDMAPortCounterSample `json:"before"`
	After    RDMAPortCounterSample `json:"after"`
	Deltas   []RDMACounterDelta    `json:"deltas"`
}

type RDMAPortCounterSample struct {
	State           string               `json:"state"`
	PhysicalState   string               `json:"physical_state"`
	LinkLayer       string               `json:"link_layer"`
	Rate            string               `json:"rate"`
	CountersPresent bool                 `json:"counters_present"`
	Counters        []RDMACounterReading `json:"counters"`
}

type RDMACounterReading struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	// Encode exact uint64 as a decimal JSON string (including explicit zero).
	RawValue       *uint64   `json:"raw_value,string,omitempty"`
	ReadStartedAt  time.Time `json:"read_started_at,omitzero"`
	ReadFinishedAt time.Time `json:"read_finished_at,omitzero"`
}

type RDMACounterDelta struct {
	Name   string `json:"name"`
	Unit   string `json:"unit"`
	Status string `json:"status"`
	// Delta is scaled into Unit; PerSecond is an approximate rate of observed
	// counter increments over the actual local read-completion interval.
	Delta              *uint64  `json:"delta,string,omitempty"`
	ElapsedNanoseconds int64    `json:"elapsed_nanoseconds,omitempty"`
	PerSecond          *float64 `json:"per_second,omitempty"`
}

// Fixed Linux standard ABI only. The PMA fallback exposes some narrower
// counters; a value at either known ceiling is conservatively suppressed.
// No vendor-specific or counters_ext fallback, no guessed wrapping width.
type rdmaCounterSpec struct {
	name, unit            string
	factor, legacyCeiling uint64
}

var rdmaCounterSpecs = [...]rdmaCounterSpec{
	{"port_xmit_data", "bytes", 4, math.MaxUint32},
	{"port_rcv_data", "bytes", 4, math.MaxUint32},
	{"port_xmit_packets", "packets", 1, math.MaxUint32},
	{"port_rcv_packets", "packets", 1, math.MaxUint32},
	{"port_xmit_wait", "ticks", 1, math.MaxUint32},
	{"port_xmit_discards", "packets", 1, math.MaxUint16},
	{"port_rcv_errors", "errors", 1, math.MaxUint16},
	{"symbol_error", "errors", 1, math.MaxUint16},
	{"link_error_recovery", "events", 1, math.MaxUint8},
	{"link_downed", "events", 1, math.MaxUint8},
}

type rdmaPortFrame struct {
	hca            string
	port           uint32
	guid           string
	id, countersID sysfsFileID
	counterIDs     []sysfsFileID
	sample         RDMAPortCounterSample
}
type rdmaHCAFrame struct {
	name, guid string
	id         sysfsFileID
}
type rdmaCounterFrame struct {
	classPresent bool
	hcas         []rdmaHCAFrame
	ports        []rdmaPortFrame
}

// CollectRDMACounterWindow keeps one trusted root open, waits between two
// bounded collections, then joins identical observed local device/port
// identities. It checks context between kernel reads; blocked kernel reads
// cannot be preempted here. Required read errors produce no partial window.
func CollectRDMACounterWindow(ctx context.Context, sysfsRoot string, interval time.Duration) (RDMACounterWindow, error) {
	if ctx == nil || sysfsRoot == "" || interval < 100*time.Millisecond || interval > 30*time.Second {
		return RDMACounterWindow{}, errors.New("invalid RDMA observation interval or root")
	}
	ctx, cancel := context.WithTimeout(ctx, interval+20*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return RDMACounterWindow{}, err
	}
	started := time.Now()
	root, err := os.OpenRoot(sysfsRoot)
	if err != nil {
		return RDMACounterWindow{}, err
	}
	defer root.Close()
	before, err := readRDMACounterFrame(ctx, root)
	if err != nil {
		return RDMACounterWindow{}, err
	}
	if err := waitRDMAInterval(ctx, interval); err != nil {
		return RDMACounterWindow{}, err
	}
	after, err := readRDMACounterFrame(ctx, root)
	if err != nil {
		return RDMACounterWindow{}, err
	}
	ports, err := joinRDMACounterFrames(before, after)
	if err != nil {
		return RDMACounterWindow{}, err
	}
	return finishRDMACounterWindow(ctx, started, interval, before.classPresent, ports)
}

func waitRDMAInterval(ctx context.Context, interval time.Duration) error {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}

func finishRDMACounterWindow(ctx context.Context, started time.Time, interval time.Duration, classPresent bool, ports []RDMAPortCounterWindow) (RDMACounterWindow, error) {
	if err := ctx.Err(); err != nil {
		return RDMACounterWindow{}, err
	}
	finished := time.Now()
	if finished.UTC().Before(started.UTC()) {
		return RDMACounterWindow{}, errors.New("RDMA observation clock reversed")
	}
	return RDMACounterWindow{Source: "linux-sysfs-rdma-counters", RequestedIntervalNanoseconds: int64(interval), StartedAt: started.UTC(), FinishedAt: finished.UTC(), RDMAClassPresent: classPresent, Ports: ports}, nil
}

func readRDMACounterFrame(ctx context.Context, root *os.Root) (rdmaCounterFrame, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c := networkCollector{ctx: ctx, root: root}
	names, present, err := c.entries("class/infiniband", 128, true)
	if err != nil {
		return rdmaCounterFrame{}, err
	}
	out := rdmaCounterFrame{classPresent: present}
	seen := map[sysfsFileID]bool{}
	for _, name := range names {
		p := "class/infiniband/" + name
		info, err := c.directory(p)
		if err != nil {
			return rdmaCounterFrame{}, err
		}
		id := networkFileID(info)
		if seen[id] {
			return rdmaCounterFrame{}, errors.New("duplicate RDMA device directory")
		}
		seen[id] = true
		guid, err := c.read(p + "/node_guid")
		if err != nil {
			return rdmaCounterFrame{}, err
		}
		// Preserve the kernel-reported GUID text, not a physical attestation.
		out.hcas = append(out.hcas, rdmaHCAFrame{name: name, guid: guid, id: id})
		ports, _, err := c.entries(p+"/ports", 32, false)
		if err != nil {
			return rdmaCounterFrame{}, err
		}
		if len(out.ports)+len(ports) > 256 {
			return rdmaCounterFrame{}, errors.New("RDMA counter port limit exceeded")
		}
		for _, namePort := range ports {
			number, err := networkNumber(namePort, false)
			if err != nil {
				return rdmaCounterFrame{}, err
			}
			port, err := c.readRDMAPortCounters(p+"/ports/"+namePort, name, number, guid)
			if err != nil {
				return rdmaCounterFrame{}, err
			}
			if seen[port.id] {
				return rdmaCounterFrame{}, errors.New("duplicate RDMA port directory")
			}
			seen[port.id] = true
			out.ports = append(out.ports, port)
		}
		current, err := c.directory(p)
		if err != nil || !os.SameFile(info, current) {
			return rdmaCounterFrame{}, errors.New("RDMA device identity changed during read")
		}
		currentGUID, err := c.read(p + "/node_guid")
		if err != nil || currentGUID != guid {
			return rdmaCounterFrame{}, errors.New("RDMA GUID changed during read")
		}
	}
	slices.SortFunc(out.ports, func(a, b rdmaPortFrame) int {
		if d := cmp.Compare(a.hca, b.hca); d != 0 {
			return d
		}
		return cmp.Compare(a.port, b.port)
	})
	if err := ctx.Err(); err != nil {
		return rdmaCounterFrame{}, err
	}
	return out, nil
}

func (c *networkCollector) readRDMAPortCounters(p, hca string, port uint32, guid string) (rdmaPortFrame, error) {
	info, err := c.directory(p)
	if err != nil {
		return rdmaPortFrame{}, err
	}
	root, err := c.root.OpenRoot(p)
	if err != nil {
		return rdmaPortFrame{}, err
	}
	defer root.Close()
	pinned, err := root.Stat(".")
	if err != nil || !os.SameFile(info, pinned) {
		return rdmaPortFrame{}, errors.New("RDMA port identity changed")
	}
	reader := networkCollector{ctx: c.ctx, root: root}
	sample, err := reader.readRDMAPortMetadata()
	if err != nil {
		return rdmaPortFrame{}, err
	}
	ids, countersID, err := reader.readStandardCounters(&sample)
	if err != nil {
		return rdmaPortFrame{}, err
	}
	current, err := reader.readRDMAPortMetadata()
	if err != nil || !sameRDMAPortMetadata(sample, current) {
		return rdmaPortFrame{}, errors.New("RDMA port metadata changed during read")
	}
	now, err := c.directory(p)
	if err != nil || !os.SameFile(info, now) {
		return rdmaPortFrame{}, errors.New("RDMA port identity changed during read")
	}
	return rdmaPortFrame{hca: hca, port: port, guid: guid, id: networkFileID(info), countersID: countersID, counterIDs: ids, sample: sample}, nil
}

func (c *networkCollector) readRDMAPortMetadata() (RDMAPortCounterSample, error) {
	var s RDMAPortCounterSample
	for _, attr := range []struct {
		name string
		dest *string
	}{
		{"state", &s.State}, {"phys_state", &s.PhysicalState}, {"link_layer", &s.LinkLayer}, {"rate", &s.Rate},
	} {
		v, err := c.read(attr.name)
		if err != nil {
			return RDMAPortCounterSample{}, err
		}
		*attr.dest = v
	}
	return s, nil
}
func sameRDMAPortMetadata(a, b RDMAPortCounterSample) bool {
	return a.State == b.State && a.PhysicalState == b.PhysicalState && a.LinkLayer == b.LinkLayer && a.Rate == b.Rate
}

func (c *networkCollector) readStandardCounters(s *RDMAPortCounterSample) ([]sysfsFileID, sysfsFileID, error) {
	ids := make([]sysfsFileID, len(rdmaCounterSpecs))
	info, err := c.root.Lstat("counters")
	if errors.Is(err, os.ErrNotExist) {
		for _, spec := range rdmaCounterSpecs {
			s.Counters = append(s.Counters, RDMACounterReading{Name: spec.name, Status: "ABSENT"})
		}
		return ids, sysfsFileID{}, nil
	}
	if err != nil {
		return nil, sysfsFileID{}, err
	}
	if !info.IsDir() {
		return nil, sysfsFileID{}, errors.New("invalid RDMA counters directory")
	}
	root, err := c.root.OpenRoot("counters")
	if err != nil {
		return nil, sysfsFileID{}, err
	}
	defer root.Close()
	pinned, err := root.Stat(".")
	if err != nil || !os.SameFile(info, pinned) {
		return nil, sysfsFileID{}, errors.New("RDMA counters directory changed")
	}
	s.CountersPresent = true
	reader := networkCollector{ctx: c.ctx, root: root}
	for i, spec := range rdmaCounterSpecs {
		reading, id, err := reader.readStandardCounter(spec.name)
		if err != nil {
			return nil, sysfsFileID{}, err
		}
		s.Counters = append(s.Counters, reading)
		ids[i] = id
	}
	current, err := c.root.Lstat("counters")
	if err != nil || !os.SameFile(info, current) {
		return nil, sysfsFileID{}, errors.New("RDMA counters directory changed during read")
	}
	return ids, networkFileID(info), nil
}

func (c *networkCollector) readStandardCounter(name string) (RDMACounterReading, sysfsFileID, error) {
	result := RDMACounterReading{Name: name, ReadStartedAt: time.Now()}
	if err := c.ctx.Err(); err != nil {
		return RDMACounterReading{}, sysfsFileID{}, err
	}
	info, err := c.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		result.Status = "ABSENT"
		result.ReadFinishedAt = time.Now()
		return result, sysfsFileID{}, nil
	}
	if err != nil {
		return RDMACounterReading{}, sysfsFileID{}, err
	}
	if !info.Mode().IsRegular() {
		return RDMACounterReading{}, sysfsFileID{}, errors.New("invalid RDMA counter attribute")
	}
	raw, err := c.read(name)
	result.ReadFinishedAt = time.Now()
	if result.ReadFinishedAt.UTC().Before(result.ReadStartedAt.UTC()) {
		return RDMACounterReading{}, sysfsFileID{}, errors.New("RDMA counter clock reversed")
	}
	switch {
	case errors.Is(err, syscall.EINVAL), errors.Is(err, syscall.EOPNOTSUPP):
		result.Status = "UNSUPPORTED"
	case err != nil:
		return RDMACounterReading{}, sysfsFileID{}, err
	default:
		v, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || strconv.FormatUint(v, 10) != raw {
			return RDMACounterReading{}, sysfsFileID{}, fmt.Errorf("invalid RDMA counter %s", name)
		}
		result.Status = "REPORTED"
		result.RawValue = &v
	}
	current, err := c.root.Lstat(name)
	if err != nil || !os.SameFile(info, current) {
		return RDMACounterReading{}, sysfsFileID{}, errors.New("RDMA counter identity changed during read")
	}
	return result, networkFileID(info), nil
}

func joinRDMACounterFrames(before, after rdmaCounterFrame) ([]RDMAPortCounterWindow, error) {
	fail := func() ([]RDMAPortCounterWindow, error) {
		return nil, errors.New("RDMA source membership or identity changed between reads")
	}
	if before.classPresent != after.classPresent || !slices.Equal(before.hcas, after.hcas) || len(before.ports) != len(after.ports) {
		return fail()
	}
	out := make([]RDMAPortCounterWindow, 0, len(before.ports))
	for i, a := range before.ports {
		b := after.ports[i]
		if a.hca != b.hca || a.port != b.port || a.guid != b.guid || a.id != b.id {
			return fail()
		}
		if a.sample.CountersPresent && b.sample.CountersPresent && a.countersID != b.countersID {
			return fail()
		}
		if len(a.counterIDs) != len(rdmaCounterSpecs) || len(b.counterIDs) != len(rdmaCounterSpecs) {
			return fail()
		}
		for j, id := range a.counterIDs {
			other := b.counterIDs[j]
			if id != (sysfsFileID{}) && other != (sysfsFileID{}) && id != other {
				return fail()
			}
		}
		p, err := deriveRDMAPortWindow(a.hca, a.port, a.guid, a.sample, b.sample)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func deriveRDMAPortWindow(hca string, port uint32, guid string, before, after RDMAPortCounterSample) (RDMAPortCounterWindow, error) {
	fail := func() (RDMAPortCounterWindow, error) {
		return RDMAPortCounterWindow{}, errors.New("invalid RDMA counter read window")
	}
	if len(before.Counters) != len(rdmaCounterSpecs) || len(after.Counters) != len(rdmaCounterSpecs) {
		return fail()
	}
	out := RDMAPortCounterWindow{HCA: hca, Port: port, NodeGUID: guid, Status: "OBSERVED", Before: before, After: after, Deltas: make([]RDMACounterDelta, 0, len(rdmaCounterSpecs))}
	if !sameRDMAPortMetadata(before, after) {
		out.Status = "PORT_METADATA_CHANGED"
	} else if before.CountersPresent != after.CountersPresent {
		out.Status = "COUNTER_SOURCE_CHANGED"
	}
	for i, spec := range rdmaCounterSpecs {
		a, b := before.Counters[i], after.Counters[i]
		if a.Name != spec.name || b.Name != spec.name {
			return fail()
		}
		if a.RawValue == nil || b.RawValue == nil {
			continue
		}
		if a.Status != "REPORTED" || b.Status != "REPORTED" || a.ReadStartedAt.IsZero() || b.ReadStartedAt.IsZero() ||
			a.ReadFinishedAt.Before(a.ReadStartedAt) || b.ReadFinishedAt.Before(b.ReadStartedAt) ||
			b.ReadStartedAt.Before(a.ReadFinishedAt) || !b.ReadFinishedAt.After(a.ReadFinishedAt) ||
			b.ReadStartedAt.UTC().Before(a.ReadFinishedAt.UTC()) || !b.ReadFinishedAt.UTC().After(a.ReadFinishedAt.UTC()) ||
			a.ReadFinishedAt.UTC().Before(a.ReadStartedAt.UTC()) || b.ReadFinishedAt.UTC().Before(b.ReadStartedAt.UTC()) {
			return fail()
		}
		if *b.RawValue < *a.RawValue {
			out.Status = "COUNTER_DISCONTINUITY"
		}
	}
	for i, spec := range rdmaCounterSpecs {
		a, b := before.Counters[i], after.Counters[i]
		d := RDMACounterDelta{Name: spec.name, Unit: spec.unit}
		switch {
		case out.Status != "OBSERVED":
			d.Status = out.Status
		case a.RawValue == nil || b.RawValue == nil:
			d.Status = "MISSING_OR_UNSUPPORTED"
		case *a.RawValue == spec.legacyCeiling || *b.RawValue == spec.legacyCeiling || *a.RawValue == math.MaxUint64 || *b.RawValue == math.MaxUint64:
			d.Status = "POSSIBLE_SATURATION"
		default:
			delta := *b.RawValue - *a.RawValue
			if delta > math.MaxUint64/spec.factor {
				d.Status = "SCALED_DELTA_OVERFLOW"
			} else {
				scaled := delta * spec.factor
				elapsed := b.ReadFinishedAt.Sub(a.ReadFinishedAt)
				rate := float64(scaled) / elapsed.Seconds()
				d.Status = "OBSERVED_DELTA"
				d.Delta = &scaled
				d.ElapsedNanoseconds = int64(elapsed)
				d.PerSecond = &rate
			}
		}
		out.Deltas = append(out.Deltas, d)
	}
	return out, nil
}
