package observation

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func coolingServer(t *testing.T, id string, status int, requests *atomic.Int32, ttl time.Duration) *CDURedfishReader {
	t.Helper()
	path := "/redfish/v1/ThermalEquipment/CDUs/" + id
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != "GET" || r.URL.Path != path {
			t.Error("unexpected CDU request")
			w.WriteHeader(400)
			return
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, cduResource(path, "#CoolingUnit.v1_5_0.CoolingUnit", fmt.Sprintf(`,"Id":%q,"EquipmentType":"CDU","Status":{"Health":"Critical"}`, id)))
	}))
	t.Cleanup(server.Close)
	config := cduConfig(server)
	config.CDUID, config.SourceID, config.TTL = id, "source-"+id, ttl
	reader, err := NewCDURedfishReader(config)
	if err != nil {
		t.Fatal(err)
	}
	return reader
}

func TestCoolingDomainObservationSharesCDUsWithoutInventingCapacity(t *testing.T) {
	var bmcRequests, aRequests, bRequests, unrelatedRequests atomic.Int32
	host := labFacilityRoute(t, labServer(t, &bmcRequests))
	host.CoolingDomainIDs = []string{"domain-a", "domain-b", "domain-c"}
	a := coolingServer(t, "a", 200, &aRequests, 8*time.Second)
	b := coolingServer(t, "b", 200, &bRequests, time.Minute)
	c := coolingServer(t, "c", 200, &unrelatedRequests, time.Minute)
	routes := []FacilityCDURoute{
		{FacilityID: "dc-1", CoolingDomainIDs: []string{"domain-a"}, Redfish: b},
		{FacilityID: "dc-1", CoolingDomainIDs: []string{"domain-b", "domain-a"}, Redfish: a},
		{FacilityID: "dc-1", CoolingDomainIDs: []string{"domain-c"}, Redfish: c},
	}
	topology, err := NewFacilityTopology("rev-1", []FacilityHostRoute{host}, routes)
	if err != nil {
		t.Fatal(err)
	}
	if bmcRequests.Load()+aRequests.Load()+bRequests.Load()+unrelatedRequests.Load() != 0 {
		t.Fatal("constructor called device")
	}
	routes[1].CoolingDomainIDs[0] = "domain-c"
	*a = *c
	first, err := topology.ObserveCoolingDomain(context.Background(), "dc-1", "domain-a")
	if err != nil {
		t.Fatal(err)
	}
	if first.TopologyRevision != "rev-1" || first.FacilityID != "dc-1" || first.CoolingDomainID != "domain-a" || len(first.CDUs) != 2 {
		t.Fatalf("wrong correlation: %+v", first)
	}
	if first.CDUs[0].Redfish.CDUID != "a" || first.CDUs[1].Redfish.CDUID != "b" || !slices.Equal(first.CDUs[0].CoolingDomainIDs, []string{"domain-a", "domain-b"}) ||
		first.CDUs[0].Redfish.Health != "Critical" || first.CDUs[0].Redfish.Secondary != nil {
		t.Fatalf("lost source identity, shared scope or unknown readings: %+v", first)
	}
	if !first.ExpiresAt.Equal(first.CDUs[0].Redfish.ExpiresAt) || !first.CollectionFreshAt(time.Now().UTC()) || first.CollectionFreshAt(first.ExpiresAt) || first.CollectionFreshAt(first.StartedAt.Add(-time.Second)) {
		t.Fatalf("wrong expiry: %+v", first)
	}
	// A caller cannot extend the collection window or pass a duplicated CDU
	// as a structurally fresh result.
	extended := first
	extended.ExpiresAt = extended.ExpiresAt.Add(time.Second)
	if extended.CollectionFreshAt(time.Now().UTC()) {
		t.Fatal("extended expiry accepted")
	}
	duplicated := first
	duplicated.CDUs = append(slices.Clone(first.CDUs), first.CDUs[0])
	if duplicated.CollectionFreshAt(time.Now().UTC()) {
		t.Fatal("duplicated CDU accepted")
	}
	first.CDUs[0].CoolingDomainIDs[0] = "mutated"
	second, err := topology.ObserveCoolingDomain(context.Background(), "dc-1", "domain-b")
	if err != nil || len(second.CDUs) != 1 || second.CDUs[0].Redfish.CDUID != "a" || !slices.Equal(second.CDUs[0].CoolingDomainIDs, []string{"domain-a", "domain-b"}) {
		t.Fatalf("shared route invalid: %+v %v", second, err)
	}
	if aRequests.Load() != 2 || bRequests.Load() != 1 || unrelatedRequests.Load() != 0 || bmcRequests.Load() != 0 {
		t.Fatal("unexpected device traffic")
	}
}

func TestCoolingTopologyRejectsAmbiguousRoutes(t *testing.T) {
	var requests atomic.Int32
	host := labFacilityRoute(t, labServer(t, &requests))
	host.CoolingDomainIDs = []string{"domain-a", "domain-b"}
	a := coolingServer(t, "a", 200, &requests, time.Minute)
	b := coolingServer(t, "b", 200, &requests, time.Minute)
	base := FacilityCDURoute{FacilityID: "dc-1", CoolingDomainIDs: []string{"domain-a"}, Redfish: a}
	for _, tc := range []struct {
		name   string
		routes func() []FacilityCDURoute
	}{
		{"unknown facility", func() []FacilityCDURoute { r := base; r.FacilityID = "dc-2"; return []FacilityCDURoute{r} }},
		{"unknown domain", func() []FacilityCDURoute {
			r := base
			r.CoolingDomainIDs = []string{"domain-c"}
			return []FacilityCDURoute{r}
		}},
		{"no domains", func() []FacilityCDURoute { r := base; r.CoolingDomainIDs = nil; return []FacilityCDURoute{r} }},
		{"duplicate domains", func() []FacilityCDURoute {
			r := base
			r.CoolingDomainIDs = []string{"domain-a", "domain-a"}
			return []FacilityCDURoute{r}
		}},
		{"no reader", func() []FacilityCDURoute { r := base; r.Redfish = nil; return []FacilityCDURoute{r} }},
		{"same physical CDU split into routes", func() []FacilityCDURoute {
			r := base
			r.CoolingDomainIDs = []string{"domain-b"}
			return []FacilityCDURoute{base, r}
		}},
		{"same CDU source alias across origins", func() []FacilityCDURoute {
			r := base
			reader := *b
			reader.sourceID = a.sourceID
			r.Redfish = &reader
			return []FacilityCDURoute{base, r}
		}},
		{"different source on canonical origin", func() []FacilityCDURoute {
			r := base
			reader := *a
			reader.sourceID = "alias"
			reader.cduID = "another"
			reader.resource = "/redfish/v1/ThermalEquipment/CDUs/another"
			r.Redfish = &reader
			return []FacilityCDURoute{base, r}
		}},
		{"source alias with host", func() []FacilityCDURoute {
			r := base
			reader := *a
			reader.sourceID = host.Redfish.sourceID
			r.Redfish = &reader
			return []FacilityCDURoute{r}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewFacilityTopology("rev-1", []FacilityHostRoute{host}, tc.routes()); !errors.Is(err, ErrFacilityTopologyInvalid) {
				t.Fatalf("accepted invalid topology: %v", err)
			}
		})
	}
	if requests.Load() != 0 {
		t.Fatal("validation contacted device")
	}
}

func TestCoolingDomainRejectsMissingOrFailedSources(t *testing.T) {
	var hostRequests, aRequests, bRequests atomic.Int32
	host := labFacilityRoute(t, labServer(t, &hostRequests))
	host.CoolingDomainIDs = []string{"domain-a", "domain-b"}
	a := coolingServer(t, "a", 200, &aRequests, time.Minute)
	b := coolingServer(t, "b", 503, &bRequests, time.Minute)
	topology, err := NewFacilityTopology("rev-1", []FacilityHostRoute{host}, []FacilityCDURoute{
		{FacilityID: "dc-1", CoolingDomainIDs: []string{"domain-a"}, Redfish: a},
		{FacilityID: "dc-1", CoolingDomainIDs: []string{"domain-a"}, Redfish: b},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range [][2]string{{"dc-2", "domain-a"}, {"dc-1", "domain-c"}, {"dc-1", "domain-b"}} {
		got, err := topology.ObserveCoolingDomain(context.Background(), scope[0], scope[1])
		if !errors.Is(err, ErrCoolingDomainUnobserved) || len(got.CDUs) != 0 {
			t.Fatalf("unknown or uncovered scope accepted: %+v %v", got, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := topology.ObserveCoolingDomain(ctx, "dc-1", "domain-a"); !errors.Is(err, ErrSourceUnavailable) || len(got.CDUs) != 0 {
		t.Fatalf("cancelled observation: %+v %v", got, err)
	}
	if aRequests.Load()+bRequests.Load()+hostRequests.Load() != 0 {
		t.Fatal("invalid requests contacted device")
	}
	if got, err := topology.ObserveCoolingDomain(context.Background(), "dc-1", "domain-a"); !errors.Is(err, ErrSourceUnavailable) || len(got.CDUs) != 0 || got.TopologyRevision != "" {
		t.Fatalf("partial observation accepted: %+v %v", got, err)
	}
	if aRequests.Load() != 1 || bRequests.Load() != 1 || hostRequests.Load() != 0 {
		t.Fatal("unexpected requests")
	}
}

func TestCoolingTopologyFacilityIsolationAndFanout(t *testing.T) {
	var hostRequests, aRequests, bRequests atomic.Int32
	first := labFacilityRoute(t, labServer(t, &hostRequests))
	first.CoolingDomainIDs = []string{"shared-name"}
	second := labFacilityRoute(t, labServer(t, &hostRequests))
	second.Host.HostID = "host-b"
	second.Host.NodeUID = "node-b-uid"
	second.FacilityID = "dc-2"
	second.CoolingDomainIDs = []string{"shared-name"}
	second.Redfish.sourceID = "bmc-second"
	a := coolingServer(t, "a", 200, &aRequests, time.Minute)
	b := coolingServer(t, "b", 200, &bRequests, time.Minute)
	hosts := []FacilityHostRoute{first, second}
	routes := []FacilityCDURoute{
		{FacilityID: "dc-1", CoolingDomainIDs: []string{"shared-name"}, Redfish: a},
		{FacilityID: "dc-2", CoolingDomainIDs: []string{"shared-name"}, Redfish: b},
	}
	topology, err := NewFacilityTopology("rev-1", hosts, routes)
	if err != nil {
		t.Fatal(err)
	}
	got, err := topology.ObserveCoolingDomain(context.Background(), "dc-2", "shared-name")
	if err != nil || len(got.CDUs) != 1 || got.CDUs[0].Redfish.CDUID != "b" || aRequests.Load() != 0 || bRequests.Load() != 1 || hostRequests.Load() != 0 {
		t.Fatalf("cross-facility source selection: %+v %v", got, err)
	}
	// A management endpoint may legitimately expose distinct CDUs. Reject
	// excessive fanout even when the endpoints/IDs are individually valid.
	var many []FacilityCDURoute
	for i := 0; i <= maxCDUsPerCoolingDomain; i++ {
		reader := *a
		reader.cduID = fmt.Sprintf("cdu-%d", i)
		reader.resource = "/redfish/v1/ThermalEquipment/CDUs/" + reader.cduID
		many = append(many, FacilityCDURoute{FacilityID: "dc-1", CoolingDomainIDs: []string{"shared-name"}, Redfish: &reader})
	}
	if _, err := NewFacilityTopology("rev-1", hosts, many[:maxCDUsPerCoolingDomain]); err != nil {
		t.Fatalf("valid bounded fanout rejected: %v", err)
	}
	if _, err := NewFacilityTopology("rev-1", hosts, many); !errors.Is(err, ErrFacilityTopologyInvalid) {
		t.Fatalf("excess fanout accepted: %v", err)
	}
	if aRequests.Load() != 0 || bRequests.Load() != 1 {
		t.Fatal("configuration contacted device")
	}
}

func TestCoolingDomainCancelsRemainingReadAtEarliestExpiry(t *testing.T) {
	var hostRequests, aRequests, bRequests atomic.Int32
	host := labFacilityRoute(t, labServer(t, &hostRequests))
	host.CoolingDomainIDs = []string{"domain-a"}
	a := coolingServer(t, "a", 200, &aRequests, time.Second)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bRequests.Add(1)
		select {
		case <-r.Context().Done():
		case <-time.After(4 * time.Second):
			t.Error("remaining read not cancelled at earliest expiry")
			w.WriteHeader(503)
		}
	}))
	defer server.Close()
	config := cduConfig(server)
	config.CDUID, config.SourceID = "b", "source-b"
	b, err := NewCDURedfishReader(config)
	if err != nil {
		t.Fatal(err)
	}
	topology, err := NewFacilityTopology("rev-1", []FacilityHostRoute{host}, []FacilityCDURoute{
		{FacilityID: "dc-1", CoolingDomainIDs: []string{"domain-a"}, Redfish: a},
		{FacilityID: "dc-1", CoolingDomainIDs: []string{"domain-a"}, Redfish: b},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := topology.ObserveCoolingDomain(ctx, "dc-1", "domain-a")
	if !errors.Is(err, ErrSourceUnavailable) || len(result.CDUs) != 0 || aRequests.Load() != 1 || bRequests.Load() != 1 || ctx.Err() != nil {
		t.Fatalf("expiry allowed partial result or cancelled caller: %+v %v", result, err)
	}
}
