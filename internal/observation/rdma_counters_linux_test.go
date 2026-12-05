package observation

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func rdmaCounterFixture(t *testing.T) string {
	t.Helper()
	root := networkFixture(t)
	base := filepath.Join(root, "class/infiniband/mlx5_0")
	if err := os.WriteFile(filepath.Join(base, "node_guid"), []byte("0123:4567:89ab:cdef\n"), 0600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(base, "ports/1/counters")
	if err := os.Mkdir(p, 0700); err != nil {
		t.Fatal(err)
	}
	for n, v := range map[string]string{
		"port_xmit_data": "100\n", "port_rcv_data": "200\n", "port_xmit_packets": "0\n",
		"port_xmit_wait": "7\n", "port_rcv_errors": "0\n", "port_xmit_discards": "3\n",
	} {
		if err := os.WriteFile(filepath.Join(p, n), []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func counterReading(t *testing.T, sample RDMAPortCounterSample, name string) RDMACounterReading {
	t.Helper()
	for _, r := range sample.Counters {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("missing %s", name)
	return RDMACounterReading{}
}
func counterDelta(t *testing.T, window RDMAPortCounterWindow, name string) RDMACounterDelta {
	t.Helper()
	for _, d := range window.Deltas {
		if d.Name == name {
			return d
		}
	}
	t.Fatalf("missing delta %s", name)
	return RDMACounterDelta{}
}

func TestCollectRDMACounterWindowLocal(t *testing.T) {
	root := rdmaCounterFixture(t)
	result, err := CollectRDMACounterWindow(context.Background(), root, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if result.Source != "linux-sysfs-rdma-counters" || !result.RDMAClassPresent || len(result.Ports) != 2 || result.FinishedAt.Before(result.StartedAt) {
		t.Fatalf("invalid result %+v", result)
	}
	p := result.Ports[0]
	if p.HCA != "mlx5_0" || p.Port != 1 || p.NodeGUID != "0123:4567:89ab:cdef" || p.Status != "OBSERVED" || !p.Before.CountersPresent {
		t.Fatalf("invalid port %+v", p)
	}
	raw := counterReading(t, p.Before, "port_xmit_packets")
	if raw.Status != "REPORTED" || raw.RawValue == nil || *raw.RawValue != 0 {
		t.Fatalf("lost explicit zero %+v", raw)
	}
	missing := counterReading(t, p.Before, "link_downed")
	if missing.Status != "ABSENT" || missing.RawValue != nil {
		t.Fatalf("missing value fabricated %+v", missing)
	}
	d := counterDelta(t, p, "port_xmit_data")
	if d.Status != "OBSERVED_DELTA" || d.Unit != "bytes" || d.Delta == nil || *d.Delta != 0 || d.PerSecond == nil || *d.PerSecond != 0 || d.ElapsedNanoseconds < int64(100*time.Millisecond) {
		t.Fatalf("invalid zero delta %+v", d)
	}
	if result.Ports[1].Before.CountersPresent || result.Ports[1].Status != "OBSERVED" {
		t.Fatal(result.Ports[1])
	}
	if d := counterDelta(t, result.Ports[1], "port_xmit_data"); d.Status != "MISSING_OR_UNSUPPORTED" || d.Delta != nil || d.PerSecond != nil {
		t.Fatal(d)
	}
	b, err := json.Marshal(result)
	if err != nil || !strings.Contains(string(b), `"raw_value":"100"`) {
		t.Fatalf("raw integers must be lossless JSON strings: %s %v", b, err)
	}
}

func testRDMASample(at time.Time, values map[string]uint64) RDMAPortCounterSample {
	s := RDMAPortCounterSample{State: "4: ACTIVE", PhysicalState: "5: LinkUp", LinkLayer: "InfiniBand", Rate: "400 Gb/sec", CountersPresent: true}
	for _, spec := range rdmaCounterSpecs {
		r := RDMACounterReading{Name: spec.name, Status: "ABSENT"}
		if v, ok := values[spec.name]; ok {
			r.RawValue = &v
			r.Status = "REPORTED"
			r.ReadStartedAt = at
			r.ReadFinishedAt = at.Add(time.Millisecond)
		}
		s.Counters = append(s.Counters, r)
	}
	return s
}

func TestRDMACounterDeltaUnitsAndDiscontinuities(t *testing.T) {
	start := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	values := map[string]uint64{"port_xmit_data": 100, "port_rcv_data": 200, "port_xmit_packets": 10, "port_xmit_wait": 7, "port_rcv_errors": 0}
	next := map[string]uint64{"port_xmit_data": 600, "port_rcv_data": 700, "port_xmit_packets": 20, "port_xmit_wait": 11, "port_rcv_errors": 2}
	before := testRDMASample(start, values)
	after := testRDMASample(start.Add(2*time.Second), next)
	p, err := deriveRDMAPortWindow("mlx5_0", 1, "guid", before, after)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]struct {
		delta uint64
		rate  float64
		unit  string
	}{
		"port_xmit_data":    {2000, 1000, "bytes"},
		"port_rcv_data":     {2000, 1000, "bytes"},
		"port_xmit_packets": {10, 5, "packets"},
		"port_xmit_wait":    {4, 2, "ticks"},
		"port_rcv_errors":   {2, 1, "errors"},
	} {
		d := counterDelta(t, p, name)
		if d.Delta == nil || *d.Delta != want.delta || d.PerSecond == nil || *d.PerSecond != want.rate || d.Unit != want.unit {
			t.Fatalf("%s: %+v", name, d)
		}
	}
	// Any observed rollback may mean a port-wide reset; suppress all deltas.
	next["port_xmit_packets"] = 1
	p, err = deriveRDMAPortWindow("mlx5_0", 1, "guid", before, testRDMASample(start.Add(2*time.Second), next))
	if err != nil || p.Status != "COUNTER_DISCONTINUITY" {
		t.Fatalf("rollback %+v %v", p, err)
	}
	for _, d := range p.Deltas {
		if d.Delta != nil || d.PerSecond != nil {
			t.Fatal(d)
		}
	}
	next["port_xmit_packets"] = 20
	after = testRDMASample(start.Add(2*time.Second), next)
	after.State = "1: DOWN"
	p, err = deriveRDMAPortWindow("mlx5_0", 1, "guid", before, after)
	if err != nil || p.Status != "PORT_METADATA_CHANGED" {
		t.Fatalf("state change %+v %v", p, err)
	}
	for _, d := range p.Deltas {
		if d.Delta != nil || d.PerSecond != nil {
			t.Fatal(d)
		}
	}
}

func TestRDMACounterDeltaSaturationOverflowAndInvalidWindow(t *testing.T) {
	start := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	before := testRDMASample(start, map[string]uint64{"port_xmit_data": 0, "port_rcv_data": 1, "port_xmit_wait": math.MaxUint32, "port_rcv_errors": math.MaxUint16})
	after := testRDMASample(start.Add(time.Second), map[string]uint64{"port_xmit_data": math.MaxUint64/4 + 1, "port_rcv_data": math.MaxUint64, "port_xmit_wait": math.MaxUint32, "port_rcv_errors": math.MaxUint16})
	p, err := deriveRDMAPortWindow("mlx5_0", 1, "guid", before, after)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"port_xmit_data": "SCALED_DELTA_OVERFLOW", "port_rcv_data": "POSSIBLE_SATURATION", "port_xmit_wait": "POSSIBLE_SATURATION", "port_rcv_errors": "POSSIBLE_SATURATION"} {
		d := counterDelta(t, p, name)
		if d.Status != want || d.Delta != nil || d.PerSecond != nil {
			t.Fatalf("%s: %+v", name, d)
		}
	}
	if got, err := deriveRDMAPortWindow("mlx5_0", 1, "guid", before, before); err == nil || !reflect.DeepEqual(got, RDMAPortCounterWindow{}) {
		t.Fatalf("accepted overlapping window: %+v %v", got, err)
	}
}

func TestCollectRDMACounterWindowRejectsInvalidSource(t *testing.T) {
	for _, v := range []string{"-1\n", "18446744073709551616\n", "+2\n", "1\n2\n", " 2\n"} {
		t.Run(v, func(t *testing.T) {
			root := rdmaCounterFixture(t)
			p := filepath.Join(root, "class/infiniband/mlx5_0/ports/1/counters/port_xmit_data")
			if err := os.WriteFile(p, []byte(v), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := CollectRDMACounterWindow(context.Background(), root, 100*time.Millisecond)
			if err == nil || !reflect.DeepEqual(got, RDMACounterWindow{}) {
				t.Fatalf("invalid data accepted %+v %v", got, err)
			}
		})
	}
	t.Run("outside root", func(t *testing.T) {
		root := rdmaCounterFixture(t)
		p := filepath.Join(root, "class/infiniband/mlx5_0/ports/1/counters/port_xmit_data")
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(t.TempDir(), "counter"), p); err != nil {
			t.Fatal(err)
		}
		if got, err := CollectRDMACounterWindow(context.Background(), root, 100*time.Millisecond); err == nil || !reflect.DeepEqual(got, RDMACounterWindow{}) {
			t.Fatalf("accepted %+v %v", got, err)
		}
	})
	t.Run("cancel window", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
		defer cancel()
		if got, err := CollectRDMACounterWindow(ctx, rdmaCounterFixture(t), time.Second); err == nil || !reflect.DeepEqual(got, RDMACounterWindow{}) {
			t.Fatalf("accepted %+v %v", got, err)
		}
	})
	for _, interval := range []time.Duration{0, -time.Second, 99 * time.Millisecond, 31 * time.Second} {
		if got, err := CollectRDMACounterWindow(context.Background(), rdmaCounterFixture(t), interval); err == nil || !reflect.DeepEqual(got, RDMACounterWindow{}) {
			t.Fatalf("accepted bad interval %+v %v", got, err)
		}
	}
}

func TestRDMACounterFrameRejectsReplacedPort(t *testing.T) {
	root := rdmaCounterFixture(t)
	r, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	before, err := readRDMACounterFrame(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, "class/infiniband/mlx5_0/ports/1")
	// Keep original directory live so its inode cannot be reused.
	if err := os.Rename(p, p+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("1.old", p); err != nil {
		t.Fatal(err)
	}
	// A noncanonical port membership cannot be used as a new window.
	if _, err := readRDMACounterFrame(context.Background(), r); err == nil {
		t.Fatal("invalid port membership accepted")
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(p+".old", p); err != nil {
		t.Fatal(err)
	}
	// Change one source identity while preserving port name and other values.
	c := filepath.Join(p, "counters/port_xmit_data")
	if err := os.Rename(c, c+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c, []byte("10000\n"), 0600); err != nil {
		t.Fatal(err)
	}
	after, err := readRDMACounterFrame(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := joinRDMACounterFrames(before, after); err == nil {
		t.Fatal("replaced counter accepted")
	}
}

func TestRDMACounterFramesReadChangedValues(t *testing.T) {
	root := rdmaCounterFixture(t)
	r, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	a, err := readRDMACounterFrame(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	c := filepath.Join(root, "class/infiniband/mlx5_0/ports/1/counters")
	for name, value := range map[string]string{"port_xmit_data": "600\n", "port_xmit_wait": "11\n", "port_rcv_errors": "2\n", "port_rcv_packets": "0\n"} {
		if err := os.WriteFile(filepath.Join(c, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	b, err := readRDMACounterFrame(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	ports, err := joinRDMACounterFrames(a, b)
	if err != nil {
		t.Fatal(err)
	}
	p := ports[0]
	for name, delta := range map[string]uint64{"port_xmit_data": 2000, "port_xmit_wait": 4, "port_rcv_errors": 2} {
		d := counterDelta(t, p, name)
		if d.Delta == nil || *d.Delta != delta || d.ElapsedNanoseconds <= 0 || d.PerSecond == nil || *d.PerSecond != float64(delta)/(time.Duration(d.ElapsedNanoseconds).Seconds()) {
			t.Fatalf("%s %+v", name, d)
		}
	}
	if d := counterDelta(t, p, "port_rcv_packets"); d.Status != "MISSING_OR_UNSUPPORTED" || d.PerSecond != nil {
		t.Fatal(d)
	}
	// A new port cannot silently be omitted from a joined window.
	if err := os.RemoveAll(filepath.Join(root, "class/infiniband/mlx5_0/ports/2")); err != nil {
		t.Fatal(err)
	}
	b, err = readRDMACounterFrame(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := joinRDMACounterFrames(a, b); err == nil {
		t.Fatal("changed membership accepted")
	}
}

func TestRDMACounterClassPresence(t *testing.T) {
	for _, present := range []bool{false, true} {
		root := t.TempDir()
		if present {
			if err := os.MkdirAll(filepath.Join(root, "class/infiniband"), 0700); err != nil {
				t.Fatal(err)
			}
		}
		got, err := CollectRDMACounterWindow(context.Background(), root, 100*time.Millisecond)
		if err != nil || got.RDMAClassPresent != present || got.Ports == nil || len(got.Ports) != 0 {
			t.Fatalf("%+v %v", got, err)
		}
	}
}
