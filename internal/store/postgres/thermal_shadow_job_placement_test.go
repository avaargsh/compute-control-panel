package postgres

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

func jobPlacementFixture(s AllocationGPUReadScope, l AllocationGPUCreateLineage, hosts []hostidentity.ObservationScope) (provider.JobDRAClaimRoster, []ThermalShadowClaimSource) {
	roster := provider.JobDRAClaimRoster{Job: provider.KubernetesResourceRef{Namespace: s.Namespace, Name: l.JobName, UID: l.JobUID, ResourceVersion: "job-rv"}, PodListResourceVersion: "pod-list-rv"}
	var sources []ThermalShadowClaimSource
	for i, host := range hosts {
		v := fmt.Sprint(i)
		member := provider.JobDRAClaimMember{Pod: provider.KubernetesResourceRef{Namespace: s.Namespace, Name: "pod-" + v, UID: "pod-uid-" + v, ResourceVersion: "pod-rv-" + v}, NodeName: "node-" + host.NodeUID, ClaimName: "claim-" + v, ClaimAlias: "gpu", ClaimTemplateName: "template"}
		roster.Members = append(roster.Members, member)
		query := provider.DRAMultiSliceQuery{ExpectedNodeUID: host.NodeUID, Devices: provider.DRADeviceSetQuery{Pod: provider.DRAPodClaimQuery{
			ExpectedJobUID: l.JobUID, ExpectedNodeName: member.NodeName, PodClaimAlias: member.ClaimAlias, ClaimTemplateName: member.ClaimTemplateName,
			Claim: provider.DRAClaimQuery{Namespace: s.Namespace, PodName: member.Pod.Name, ExpectedPodUID: member.Pod.UID, ClaimName: member.ClaimName, ExpectedClaimUID: "claim-uid-" + v}}}}
		sources = append(sources, ThermalShadowClaimSource{Binding: hostidentity.Binding{HostID: host.HostID, ProviderID: host.ProviderID, ClusterScope: host.ClusterScope, NodeUID: host.NodeUID, Subject: "subject-" + host.HostID}, Query: query})
	}
	return roster, sources
}

func jobPlacementMember(s AllocationGPUReadScope, l AllocationGPUCreateLineage, h ThermalShadowHoldStatus, roster provider.JobDRAClaimRoster, src ThermalShadowClaimSource) ThermalShadowPlacementObservation {
	b, c := src.Binding, src.Query.Devices.Pod.Claim
	host := hostidentity.ObservationScope{TenantID: s.TenantID, HostID: b.HostID, ProviderID: b.ProviderID, ClusterScope: b.ClusterScope, NodeUID: b.NodeUID}
	now := time.Now().UTC()
	p := ThermalShadowPlacementObservation{Lineage: l, Host: host, FacilityID: h.FacilityID, TopologyRevision: h.TopologyRevision, DemandSHA256: h.DemandSHA256, DeclarationExpired: h.EvidenceExpired,
		Result: ThermalUndeclaredHost, PodUID: c.ExpectedPodUID, ClaimUID: c.ExpectedClaimUID, ClaimResourceVersion: "claim-rv", ScheduledDeviceCount: 1,
		ObservedAt: now, ValidUntil: now.Add(10 * time.Second)}
	for _, m := range roster.Members {
		if m.Pod.UID == p.PodUID {
			p.PodResourceVersion = m.Pod.ResourceVersion
		}
	}
	for _, charge := range h.HostCharges {
		if charge.Host == host {
			p.Result = ThermalDeclaredHostMatch
			p.DeclaredHostCharges = append(p.DeclaredHostCharges, charge)
		}
	}
	p.ScheduledDevices = []pd.ScheduledDevice{{Driver: "driver", Pool: "pool", Device: "device-" + p.ClaimUID, NodeUID: host.NodeUID, PodUID: p.PodUID, ClaimUID: p.ClaimUID, PodResourceVersion: p.PodResourceVersion, ClaimResourceVersion: p.ClaimResourceVersion, SliceUID: "slice-" + host.NodeUID, SliceResourceVersion: "slice-rv"}}
	return p
}

func TestCollectThermalShadowJobPlacement(t *testing.T) {
	for _, name := range []string{"matched", "reverse inputs", "same host multiple pods", "undeclared host", "plugin references", "expired declaration",
		"missing source", "extra source", "duplicate pod pin", "duplicate claim pin", "wrong node name", "wrong claim name", "wrong alias", "cross cluster", "wrong host binding", "same UID different host",
		"duplicate device", "slice revision drift", "slice node conflict", "member pod revision", "claim revision drift", "device identity drift", "member hold drift", "member wrong lineage", "expired evidence", "stale observation", "future observation", "missing devices", "collection failure",
		"roster added pod", "roster version drift", "hold drift", "lineage drift", "cancelled", "invalid window"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s, host, h, _, input := thermalPlacementFixture()
			l := input.Lineage
			l.JobName = "job"
			other := h.HostCharges[3].Host
			hosts := []hostidentity.ObservationScope{host, other}
			if name == "same host multiple pods" || name == "slice revision drift" {
				hosts[1] = host
			}
			if name == "undeclared host" {
				hosts[1].HostID = "outside"
				hosts[1].NodeUID = "outside-node"
			}
			if name == "expired declaration" {
				h.EvidenceExpired = true
			}
			roster, sources := jobPlacementFixture(s, l, hosts)
			window := 10 * time.Second
			switch name {
			case "reverse inputs":
				sources[0], sources[1] = sources[1], sources[0]
			case "missing source":
				sources = sources[:1]
			case "extra source":
				sources = append(sources, sources[0])
			case "duplicate pod pin":
				sources[1].Query.Devices.Pod.Claim.ExpectedPodUID = sources[0].Query.Devices.Pod.Claim.ExpectedPodUID
			case "duplicate claim pin":
				sources[1].Query.Devices.Pod.Claim.ExpectedClaimUID = sources[0].Query.Devices.Pod.Claim.ExpectedClaimUID
			case "wrong node name":
				sources[1].Query.Devices.Pod.ExpectedNodeName = "wrong"
			case "wrong claim name":
				sources[1].Query.Devices.Pod.Claim.ClaimName = "wrong"
			case "wrong alias":
				sources[1].Query.Devices.Pod.PodClaimAlias = "wrong"
			case "cross cluster":
				sources[1].Binding.ClusterScope = "foreign"
			case "wrong host binding":
				sources[1].Binding.ProviderID = "foreign"
			case "same UID different host":
				sources[1].Binding.NodeUID = host.NodeUID
				sources[1].Query.ExpectedNodeUID = host.NodeUID
			case "invalid window":
				window = time.Minute
			}
			holds, lineages, rosters, collects := 0, 0, 0, 0
			readHold := func(context.Context) (ThermalShadowHoldStatus, error) {
				holds++
				v := h
				if holds == 2 && name == "hold drift" {
					v.DemandSHA256 = "changed"
				}
				return v, nil
			}
			readLineage := func(context.Context) (AllocationGPUCreateLineage, error) {
				lineages++
				v := l
				if lineages == 2 && name == "lineage drift" {
					v.CreateVersion++
				}
				if lineages == 2 && name == "cancelled" {
					cancel()
				}
				return v, nil
			}
			readRoster := func(_ context.Context, q provider.KubernetesJobQuery) (provider.JobDRAClaimRoster, error) {
				rosters++
				if q != jobRosterQuery(l) {
					t.Fatalf("wrong job query %+v", q)
				}
				v := roster
				if rosters == 2 && name == "roster version drift" {
					v.PodListResourceVersion = "changed"
				}
				if rosters == 2 && name == "roster added pod" {
					v.Members = append(append([]provider.JobDRAClaimMember(nil), v.Members...), v.Members[0])
				}
				return v, nil
			}
			collect := func(_ context.Context, src ThermalShadowClaimSource) (ThermalShadowPlacementObservation, error) {
				collects++
				v := jobPlacementMember(s, l, h, roster, src)
				second := src.Query.Devices.Pod.Claim.PodName == "pod-1"
				switch name {
				case "plugin references":
					if second {
						v.PodPluginReferenceCount = 3
					}
				case "duplicate device":
					if second {
						v.ScheduledDevices[0].Device = "device-claim-uid-0"
					}
				case "slice revision drift":
					if second {
						v.ScheduledDevices[0].SliceResourceVersion = "changed"
					}
				case "slice node conflict":
					if second {
						v.ScheduledDevices[0].SliceUID = "slice-" + host.NodeUID
					}
				case "member pod revision":
					v.PodResourceVersion = "changed"
				case "claim revision drift":
					if collects > 2 {
						v.ClaimResourceVersion = "changed"
						v.ScheduledDevices[0].ClaimResourceVersion = "changed"
					}
				case "device identity drift":
					if collects > 2 {
						v.ScheduledDevices[0].Device = "changed"
					}
				case "member hold drift":
					v.DemandSHA256 = "changed"
				case "member wrong lineage":
					v.Lineage.CreateVersion++
				case "expired evidence":
					v.ValidUntil = time.Now().Add(-time.Second)
				case "stale observation":
					v.ObservedAt = time.Now().Add(-time.Second)
				case "future observation":
					v.ObservedAt = time.Now().Add(time.Second)
				case "missing devices":
					v.ScheduledDevices = nil
				case "collection failure":
					return v, errors.New("denied")
				}
				return v, nil
			}
			got, err := collectThermalShadowJobPlacement(ctx, s, h.FacilityID, sources, window, readHold, readLineage, readRoster, collect)
			switch name {
			case "matched", "reverse inputs", "same host multiple pods", "undeclared host", "plugin references", "expired declaration":
				if err != nil || len(got.Members) != 2 || got.Members[0].PodUID != "pod-uid-0" || collects != 4 || holds != 2 || lineages != 2 || rosters != 2 ||
					got.DeclarationExpired != h.EvidenceExpired || !got.ValidUntil.After(got.ObservedThrough) || got.ObservedThrough.Before(got.ObservedFrom) {
					t.Fatalf("result %+v err=%v counts %d/%d/%d/%d", got, err, holds, lineages, rosters, collects)
				}
				if name == "undeclared host" {
					if len(got.UndeclaredHosts) != 1 || got.UndeclaredHosts[0] != hosts[1] {
						t.Fatal("undeclared lost")
					}
				} else if len(got.UndeclaredHosts) != 0 {
					t.Fatal("false drift")
				}
				wantMissing := 0
				if name == "undeclared host" || name == "same host multiple pods" {
					wantMissing = 1
				}
				if len(got.DeclaredHostsWithoutObservation) != wantMissing {
					t.Fatalf("wrong unobserved hosts %+v", got.DeclaredHostsWithoutObservation)
				}
				if name == "plugin references" && got.PodPluginReferenceCount != 3 {
					t.Fatal("plugin references double counted or lost")
				}
			default:
				if !errors.Is(err, ErrThermalShadowPlacementUnproven) || !reflect.DeepEqual(got, ThermalShadowJobPlacementObservation{}) {
					t.Fatalf("unsafe result %+v %v", got, err)
				}
				switch name {
				case "missing source", "extra source", "duplicate pod pin", "duplicate claim pin", "wrong node name", "wrong claim name", "wrong alias", "cross cluster", "wrong host binding", "same UID different host", "invalid window":
					if collects != 0 {
						t.Fatal("collected despite invalid complete roster mapping")
					}
				}
			}
		})
	}
}

// Reuse the real persisted multi-host hold and current CREATE/Job pin from
// the existing mandatory disposable PostgreSQL fixture. API/kubelet/host
// observations remain synthetic; this only verifies the batch DB fences.
func checkThermalShadowJobPlacementPostgres(t *testing.T, ctx context.Context, s AllocationGPUReadScope,
	readHold func(context.Context) (ThermalShadowHoldStatus, error),
	readLineage func(context.Context) (AllocationGPUCreateLineage, error)) {
	t.Helper()
	h, err := readHold(ctx)
	if err != nil {
		t.Fatal(err)
	}
	l, err := readLineage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var hosts []hostidentity.ObservationScope
	seen := map[hostidentity.ObservationScope]bool{}
	for _, c := range h.HostCharges {
		if !seen[c.Host] {
			hosts = append(hosts, c.Host)
			seen[c.Host] = true
		}
	}
	if len(hosts) != 2 {
		t.Fatalf("fixture needs two declared hosts: %+v", hosts)
	}
	roster, sources := jobPlacementFixture(s, l, hosts)
	readRoster := func(_ context.Context, q provider.KubernetesJobQuery) (provider.JobDRAClaimRoster, error) {
		if q != jobRosterQuery(l) {
			return provider.JobDRAClaimRoster{}, errors.New("wrong lineage")
		}
		return roster, nil
	}
	collect := func(ctx context.Context, src ThermalShadowClaimSource) (ThermalShadowPlacementObservation, error) {
		current, err := readLineage(ctx)
		if err != nil {
			return ThermalShadowPlacementObservation{}, err
		}
		currentHold, err := readHold(ctx)
		if err != nil {
			return ThermalShadowPlacementObservation{}, err
		}
		return jobPlacementMember(s, current, currentHold, roster, src), nil
	}
	got, err := collectThermalShadowJobPlacement(ctx, s, h.FacilityID, sources, 10*time.Second, readHold, readLineage, readRoster, collect)
	if err != nil || len(got.Members) != 2 || len(got.UndeclaredHosts) != 0 || len(got.DeclaredHostsWithoutObservation) != 0 {
		t.Fatalf("batch DB comparison %+v %v", got, err)
	}
	n := 0
	countCollect := func(ctx context.Context, src ThermalShadowClaimSource) (ThermalShadowPlacementObservation, error) {
		n++
		return collect(ctx, src)
	}
	if got, err := collectThermalShadowJobPlacement(ctx, s, h.FacilityID, sources[:1], 10*time.Second, readHold, readLineage, readRoster, countCollect); !errors.Is(err, ErrThermalShadowPlacementUnproven) || !reflect.DeepEqual(got, ThermalShadowJobPlacementObservation{}) || n != 0 {
		t.Fatalf("partial roster accepted %+v %v", got, err)
	}
	if after, err := readHold(ctx); err != nil || !reflect.DeepEqual(h, after) {
		t.Fatalf("batch changed hold %+v %v", after, err)
	}
	t.Log("thermal_shadow_job_placement=PASS postgres=real external_observations=synthetic pods=2 hosts=2 partial_roster=denied hold=unchanged physical_use=false")
}
