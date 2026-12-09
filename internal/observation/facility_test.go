package observation

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

var labHost = hostidentity.ObservationScope{TenantID: "tenant-a", HostID: "host-a", ProviderID: "provider-a", ClusterScope: "cluster-a", NodeUID: "node-a-uid"}

func labFacilityRoute(t *testing.T, s *httptest.Server) FacilityHostRoute {
	t.Helper()
	r, err := NewRedfishReader(redfishConfig(s))
	if err != nil {
		t.Fatal(err)
	}
	return FacilityHostRoute{Host: labHost, FacilityID: "dc-1", RackID: "rack-1", PowerDomainIDs: []string{"pdu-b", "pdu-a"}, CoolingDomainIDs: []string{"cdu-1"}, Redfish: r}
}

func labServer(t *testing.T, requests *atomic.Int32) *httptest.Server {
	t.Helper()
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, metricsBody(`,"PowerWatts":{"Reading":550.5},"TemperatureCelsius":{"Reading":28}`))
	}))
	t.Cleanup(s.Close)
	return s
}

// Use the existing bracketed receipt producer, not a forged HostLiveness
// struct. These are synthetic authenticated-reader inputs, not hardware proof.
func labLiveness(ctx context.Context, scope hostidentity.ObservationScope, epoch, sequence int64, nodeRV, leaseRV string, recordedAt time.Time, ttl time.Duration) (hostidentity.HostLiveness, error) {
	expires := time.Now().UTC().Add(ttl)
	return hostidentity.ObserveHostLiveness(ctx, scope, func(context.Context) (hostidentity.HeartbeatObservation, error) {
		return hostidentity.HeartbeatObservation{Scope: scope, Epoch: epoch, Sequence: sequence, ObservedAt: time.Now().UTC(), LastRecordedAt: recordedAt, Freshness: hostidentity.HeartbeatFreshness{State: hostidentity.HeartbeatFresh, ExpiresAt: expires}}, nil
	}, func(context.Context) (hostidentity.NodeLeaseEvidence, error) {
		return hostidentity.NodeLeaseEvidence{Scope: scope, ObservedAt: time.Now().UTC(), ExpiresAt: expires, NodeResourceVersion: nodeRV, LeaseUID: "lease-a", LeaseResourceVersion: leaseRV, Fresh: true}, nil
	}, 20*time.Second)
}

func TestFacilityTopologyObserve(t *testing.T) {
	var requests atomic.Int32
	s := labServer(t, &requests)
	route := labFacilityRoute(t, s)
	topology, err := NewFacilityTopology("revision-1", []FacilityHostRoute{route}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Constructor and returned result must not alias external domain slices.
	route.PowerDomainIDs[0] = "mutated"
	var wrongRequests atomic.Int32
	wrongServer := labServer(t, &wrongRequests)
	other := labFacilityRoute(t, wrongServer)
	*route.Redfish = *other.Redfish
	recorded := time.Now().UTC().Add(-time.Second)
	reads := 0
	var firstExpiry time.Time
	read := func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLiveness, error) {
		reads++
		if scope != labHost {
			t.Fatal("wrong authorized scope")
		}
		if reads == 1 && requests.Load() != 0 {
			t.Fatal("BMC called before host receipt")
		}
		if reads == 2 && requests.Load() != 1 {
			t.Fatal("host recheck did not follow BMC")
		}
		liveness, err := labLiveness(ctx, scope, 1, 2, "rv-1", "rv-2", recorded, 10*time.Second)
		if reads == 1 {
			firstExpiry = liveness.ExpiresAt
		}
		return liveness, err
	}
	got, err := topology.Observe(context.Background(), labHost, read)
	if err != nil {
		t.Fatal(err)
	}
	if got.Host != labHost || got.TopologyRevision != "revision-1" || got.FacilityID != "dc-1" || got.RackID != "rack-1" || strings.Join(got.PowerDomainIDs, ",") != "pdu-a,pdu-b" || strings.Join(got.CoolingDomainIDs, ",") != "cdu-1" {
		t.Fatalf("incorrect topology: %+v", got)
	}
	if got.Redfish.PowerWatts == nil || got.Redfish.PowerWatts.Value != 550.5 || got.Redfish.TemperatureCelsius == nil || got.Redfish.TemperatureCelsius.Value != 28 {
		t.Fatalf("incorrect metrics: %+v", got.Redfish)
	}
	if got.Redfish.StartedAt.Before(got.HostObservedBefore) || got.HostObservedAfter.Before(got.Redfish.FinishedAt) || !got.ExpiresAt.Equal(firstExpiry) || !got.ExpiresAt.Before(got.Redfish.ExpiresAt) || !got.CollectionFreshAt(time.Now().UTC()) || got.CollectionFreshAt(got.ExpiresAt) {
		t.Fatalf("incorrect bracket or expiry: %+v", got)
	}
	if reads != 2 || requests.Load() != 1 || wrongRequests.Load() != 0 {
		t.Fatalf("unexpected reads: host=%d BMC=%d", reads, requests.Load())
	}
	got.PowerDomainIDs[0] = "mutated-output"
	got2, err := topology.Observe(context.Background(), labHost, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLiveness, error) {
		return labLiveness(ctx, scope, 1, 2, "rv-1", "rv-2", recorded, 10*time.Second)
	})
	if err != nil || strings.Join(got2.PowerDomainIDs, ",") != "pdu-a,pdu-b" {
		t.Fatalf("topology mutated: %+v %v", got2, err)
	}
}

func TestFacilityTopologyRejectsAmbiguousRoutes(t *testing.T) {
	var requests atomic.Int32
	s := labServer(t, &requests)
	otherServer := labServer(t, &requests)
	for _, tc := range []struct {
		name  string
		alter func(*FacilityHostRoute)
	}{
		{"missing scope", func(r *FacilityHostRoute) { r.Host.NodeUID = "" }},
		{"missing facility", func(r *FacilityHostRoute) { r.FacilityID = "" }},
		{"missing rack", func(r *FacilityHostRoute) { r.RackID = "" }},
		{"missing power domains", func(r *FacilityHostRoute) { r.PowerDomainIDs = nil }},
		{"duplicate domain", func(r *FacilityHostRoute) { r.PowerDomainIDs = []string{"pdu-a", "pdu-a"} }},
		{"invalid cooling domain", func(r *FacilityHostRoute) { r.CoolingDomainIDs = []string{"../cdu"} }},
		{"nil reader", func(r *FacilityHostRoute) { r.Redfish = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := labFacilityRoute(t, s)
			tc.alter(&r)
			if _, err := NewFacilityTopology("revision-1", []FacilityHostRoute{r}, nil); !errors.Is(err, ErrFacilityTopologyInvalid) {
				t.Fatalf("accepted invalid route: %v", err)
			}
		})
	}
	base := labFacilityRoute(t, s)
	newRoute := func() FacilityHostRoute {
		r := labFacilityRoute(t, otherServer)
		c := redfishConfig(otherServer)
		c.SourceID = "bmc-2"
		reader, err := NewRedfishReader(c)
		if err != nil {
			t.Fatal(err)
		}
		r.Host.HostID = "host-b"
		r.Host.NodeUID = "node-b-uid"
		r.RackID = "rack-2"
		r.Redfish = reader
		return r
	}
	for _, tc := range []struct {
		name  string
		alter func(*FacilityHostRoute)
	}{
		{"successor UID under same host", func(r *FacilityHostRoute) { r.Host.HostID = base.Host.HostID }},
		{"same Node UID under second host", func(r *FacilityHostRoute) { r.Host.NodeUID = base.Host.NodeUID }},
		{"same BMC chassis under different host", func(r *FacilityHostRoute) { r.Redfish = base.Redfish }},
		{"same source ID on different origin", func(r *FacilityHostRoute) {
			c := redfishConfig(otherServer)
			reader, err := NewRedfishReader(c)
			if err != nil {
				t.Fatal(err)
			}
			r.Redfish = reader
		}},
		{"different source ID on same origin", func(r *FacilityHostRoute) {
			c := redfishConfig(s)
			c.SourceID = "alias"
			reader, err := NewRedfishReader(c)
			if err != nil {
				t.Fatal(err)
			}
			r.Redfish = reader
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRoute()
			tc.alter(&r)
			if _, err := NewFacilityTopology("revision-1", []FacilityHostRoute{base, r}, nil); !errors.Is(err, ErrFacilityTopologyInvalid) {
				t.Fatalf("accepted conflicting route: %v", err)
			}
		})
	}
	// Different racks may share the same upstream power/cooling domains.
	if _, err := NewFacilityTopology("revision-1", []FacilityHostRoute{base, newRoute()}, nil); err != nil {
		t.Fatalf("shared domains rejected: %v", err)
	}
	if requests.Load() != 0 {
		t.Fatal("topology validation contacted BMC")
	}
}

func TestFacilityTopologyObserveRejectsUnprovenIdentity(t *testing.T) {
	var requests atomic.Int32
	s := labServer(t, &requests)
	topology, err := NewFacilityTopology("revision-1", []FacilityHostRoute{labFacilityRoute(t, s)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, alter := range []func(*hostidentity.ObservationScope){func(s *hostidentity.ObservationScope) { s.TenantID = "tenant-b" }, func(s *hostidentity.ObservationScope) { s.ProviderID = "provider-b" }, func(s *hostidentity.ObservationScope) { s.ClusterScope = "cluster-b" }, func(s *hostidentity.ObservationScope) { s.NodeUID = "successor" }} {
		foreign := labHost
		alter(&foreign)
		if got, err := topology.Observe(context.Background(), foreign, func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLiveness, error) {
			t.Fatal("foreign scope called source")
			return hostidentity.HostLiveness{}, nil
		}); !errors.Is(err, ErrFacilityScopeMismatch) || got.TopologyRevision != "" {
			t.Fatalf("scope accepted: %+v %v", got, err)
		}
	}
	// Bare status does not yield a bracketed receipt.
	if got, err := topology.Observe(context.Background(), labHost, func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLiveness, error) {
		return hostidentity.HostLiveness{Corroborated: true, ExpiresAt: time.Now().Add(time.Minute)}, nil
	}); !errors.Is(err, ErrFacilityIdentityUnproven) || got.TopologyRevision != "" {
		t.Fatalf("bare status accepted: %+v %v", got, err)
	}
	if requests.Load() != 0 {
		t.Fatal("unproven scope contacted BMC")
	}
	for _, tc := range []struct {
		name   string
		second func(context.Context, hostidentity.ObservationScope, time.Time) (hostidentity.HostLiveness, error)
	}{
		{"epoch change", func(ctx context.Context, s hostidentity.ObservationScope, r time.Time) (hostidentity.HostLiveness, error) {
			return labLiveness(ctx, s, 2, 2, "rv-1", "rv-2", r, 10*time.Second)
		}},
		{"sequence change", func(ctx context.Context, s hostidentity.ObservationScope, r time.Time) (hostidentity.HostLiveness, error) {
			return labLiveness(ctx, s, 1, 3, "rv-1", "rv-2", r, 10*time.Second)
		}},
		{"node revision change", func(ctx context.Context, s hostidentity.ObservationScope, r time.Time) (hostidentity.HostLiveness, error) {
			return labLiveness(ctx, s, 1, 2, "rv-3", "rv-2", r, 10*time.Second)
		}},
		{"lease revision change", func(ctx context.Context, s hostidentity.ObservationScope, r time.Time) (hostidentity.HostLiveness, error) {
			return labLiveness(ctx, s, 1, 2, "rv-1", "rv-4", r, 10*time.Second)
		}},
		{"foreign receipt", func(ctx context.Context, s hostidentity.ObservationScope, r time.Time) (hostidentity.HostLiveness, error) {
			s.TenantID = "tenant-b"
			return labLiveness(ctx, s, 1, 2, "rv-1", "rv-2", r, 10*time.Second)
		}},
		{"recheck denied", func(context.Context, hostidentity.ObservationScope, time.Time) (hostidentity.HostLiveness, error) {
			return hostidentity.HostLiveness{}, errors.New("denied: upstream secret")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorded := time.Now().UTC().Add(-time.Second)
			reads := 0
			got, err := topology.Observe(context.Background(), labHost, func(ctx context.Context, s hostidentity.ObservationScope) (hostidentity.HostLiveness, error) {
				reads++
				if reads == 1 {
					return labLiveness(ctx, s, 1, 2, "rv-1", "rv-2", recorded, 10*time.Second)
				}
				return tc.second(ctx, s, recorded)
			})
			if !errors.Is(err, ErrFacilityIdentityUnproven) || got.TopologyRevision != "" || got.Redfish.PowerWatts != nil || strings.Contains(err.Error(), "upstream secret") {
				t.Fatalf("unproven identity accepted: %+v %v", got, err)
			}
		})
	}
	if requests.Load() != 6 {
		t.Fatalf("expected one BMC read per recheck case, got %d", requests.Load())
	}
}

func TestFacilityTopologyRejectsCachedReceiptsAndCancelledRead(t *testing.T) {
	var requests atomic.Int32
	s := labServer(t, &requests)
	topology, err := NewFacilityTopology("revision-1", []FacilityHostRoute{labFacilityRoute(t, s)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	recorded := time.Now().UTC().Add(-time.Second)
	cached, err := labLiveness(context.Background(), labHost, 1, 2, "rv-1", "rv-2", recorded, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// A valid but previously obtained receipt cannot be reused as a fresh read.
	time.Sleep(time.Millisecond)
	readCached := func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLiveness, error) {
		return cached, nil
	}
	if got, err := topology.Observe(context.Background(), labHost, readCached); !errors.Is(err, ErrFacilityIdentityUnproven) || got.TopologyRevision != "" || requests.Load() != 0 {
		t.Fatalf("cached initial receipt accepted: %+v %v", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := topology.Observe(ctx, labHost, func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLiveness, error) {
		t.Fatal("cancelled observation got to host reader")
		return cached, nil
	}); !errors.Is(err, ErrFacilityIdentityUnproven) || got.TopologyRevision != "" || requests.Load() != 0 {
		t.Fatalf("cancelled observation proceeded: %+v %v", got, err)
	}
	reads := 0
	if got, err := topology.Observe(context.Background(), labHost, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLiveness, error) {
		reads++
		if reads == 1 {
			cached, err = labLiveness(ctx, scope, 1, 2, "rv-1", "rv-2", recorded, 10*time.Second)
			return cached, err
		}
		return cached, nil
	}); !errors.Is(err, ErrFacilityIdentityUnproven) || got.TopologyRevision != "" || requests.Load() != 1 {
		t.Fatalf("cached final receipt accepted: %+v %v", got, err)
	}
}

func TestFacilityTopologySourceFailureReturnsNoPartialObservation(t *testing.T) {
	var requests atomic.Int32
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "secret upstream detail", http.StatusForbidden)
	}))
	defer s.Close()
	topology, err := NewFacilityTopology("revision-1", []FacilityHostRoute{labFacilityRoute(t, s)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	got, err := topology.Observe(context.Background(), labHost, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLiveness, error) {
		reads++
		return labLiveness(ctx, scope, 1, 2, "rv-1", "rv-2", time.Now().UTC().Add(-time.Second), 10*time.Second)
	})
	if !errors.Is(err, ErrSourcePermission) || got.TopologyRevision != "" || got.Redfish.PowerWatts != nil || reads != 1 || requests.Load() != 1 {
		t.Fatalf("source failure exposed partial observation: %+v %v", got, err)
	}
}

func TestFacilityTopologyCanonicalOriginAndMultiChassis(t *testing.T) {
	var requests atomic.Int32
	s := labServer(t, &requests)
	first := labFacilityRoute(t, s)
	second := labFacilityRoute(t, s)
	second.Host.HostID, second.Host.NodeUID = "host-b", "node-b"
	c := redfishConfig(s)
	c.ChassisID = "Chassis2"
	r, err := NewRedfishReader(c)
	if err != nil {
		t.Fatal(err)
	}
	second.Redfish = r
	if _, err := NewFacilityTopology("revision-1", []FacilityHostRoute{first, second}, nil); err != nil {
		t.Fatalf("different chassis on one BMC rejected: %v", err)
	}
	// Equivalent origin spellings must not bypass the exact BMC route conflict.
	c.ChassisID = "Chassis1"
	c.Endpoint = "https://bmc.example"
	first.Redfish, err = NewRedfishReader(c)
	if err != nil {
		t.Fatal(err)
	}
	c.Endpoint = "https://BMC.EXAMPLE.:00443"
	second.Redfish, err = NewRedfishReader(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewFacilityTopology("revision-1", []FacilityHostRoute{first, second}, nil); !errors.Is(err, ErrFacilityTopologyInvalid) {
		t.Fatalf("canonical origin alias accepted: %v", err)
	}
	if requests.Load() != 0 {
		t.Fatal("topology validation contacted BMC")
	}
}

func TestFacilityTopologyUsesEarlierRecheckExpiry(t *testing.T) {
	var requests atomic.Int32
	s := labServer(t, &requests)
	topology, err := NewFacilityTopology("revision-1", []FacilityHostRoute{labFacilityRoute(t, s)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	recorded := time.Now().UTC().Add(-time.Second)
	reads := 0
	var secondExpiry time.Time
	got, err := topology.Observe(context.Background(), labHost, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLiveness, error) {
		reads++
		ttl := 10 * time.Second
		if reads == 2 {
			ttl = 5 * time.Second
		}
		result, err := labLiveness(ctx, scope, 1, 2, "rv-1", "rv-2", recorded, ttl)
		if reads == 2 {
			secondExpiry = result.ExpiresAt
		}
		return result, err
	})
	if err != nil || !got.ExpiresAt.Equal(secondExpiry) || got.CollectionFreshAt(secondExpiry) {
		t.Fatalf("earlier recheck expiry not enforced: %+v %v", got, err)
	}
}
