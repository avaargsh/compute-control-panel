package gpuobservation

import (
	"testing"
	"time"
)

func correlationFixture() (PodResourceSnapshot, IdentityFrame, IdentityFrame) {
	t := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	snapshot := PodResourceSnapshot{StartedAt: t.Add(time.Second), FinishedAt: t.Add(2 * time.Second), PluginAssignments: []PluginAssignment{{Namespace: "ns", Pod: "p", Container: "worker", ResourceName: "nvidia.com/gpu", DeviceID: "opaque"}}, ClaimReferences: []ClaimAssignment{{Namespace: "ns", Pod: "p", Container: "worker", ClaimNamespace: "ns", ClaimName: "claim"}}}
	before := IdentityFrame{ReadStarted: t, ReadFinished: t.Add(500 * time.Millisecond), NodeName: "node", NodeUID: "node-uid", NodeResourceVersion: "rv/1", Pods: []PodIdentity{{Namespace: "ns", Name: "p", UID: "pod-uid", ResourceVersion: "rv/2", NodeName: "node"}}}
	after := before
	after.ReadStarted = t.Add(2500 * time.Millisecond)
	after.ReadFinished = t.Add(3 * time.Second)
	after.Pods = append([]PodIdentity(nil), before.Pods...)
	return snapshot, before, after
}

func TestCorrelatePodResourcesStableIdentity(t *testing.T) {
	s, b, a := correlationFixture()
	got, err := CorrelatePodResources(s, b, a, "node-uid", 5*time.Second)
	if err != nil || len(got) != 1 || got[0].UID != "pod-uid" || got[0].NodeName != "node" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	a.Pods[0].UID = "changed"
	if got[0].UID != "pod-uid" {
		t.Fatal("result aliases input")
	}
}

func TestCorrelatePodResourcesRejectsUnstableIdentity(t *testing.T) {
	cases := map[string]func(*PodResourceSnapshot, *IdentityFrame, *IdentityFrame){
		"recreated pod":              func(_ *PodResourceSnapshot, _ *IdentityFrame, a *IdentityFrame) { a.Pods[0].UID = "new-uid" },
		"changed pod revision":       func(_ *PodResourceSnapshot, _ *IdentityFrame, a *IdentityFrame) { a.Pods[0].ResourceVersion = "rv/3" },
		"recreated node":             func(_ *PodResourceSnapshot, _ *IdentityFrame, a *IdentityFrame) { a.NodeUID = "new-node" },
		"changed node revision":      func(_ *PodResourceSnapshot, _ *IdentityFrame, a *IdentityFrame) { a.NodeResourceVersion = "other" },
		"moved pod":                  func(_ *PodResourceSnapshot, _ *IdentityFrame, a *IdentityFrame) { a.Pods[0].NodeName = "other" },
		"deleting pod":               func(_ *PodResourceSnapshot, _ *IdentityFrame, a *IdentityFrame) { a.Pods[0].Deleting = true },
		"missing pod":                func(_ *PodResourceSnapshot, _ *IdentityFrame, a *IdentityFrame) { a.Pods = nil },
		"duplicate pod":              func(_ *PodResourceSnapshot, _ *IdentityFrame, a *IdentityFrame) { a.Pods = append(a.Pods, a.Pods[0]) },
		"before overlaps collection": func(s *PodResourceSnapshot, b *IdentityFrame, _ *IdentityFrame) { b.ReadFinished = s.FinishedAt },
		"after overlaps collection":  func(s *PodResourceSnapshot, _ *IdentityFrame, a *IdentityFrame) { a.ReadStarted = s.StartedAt },
		"stale window": func(_ *PodResourceSnapshot, _ *IdentityFrame, a *IdentityFrame) {
			a.ReadFinished = a.ReadFinished.Add(time.Minute)
		},
		"unknown positive assignment": func(s *PodResourceSnapshot, _ *IdentityFrame, _ *IdentityFrame) {
			s.PluginAssignments = append(s.PluginAssignments, PluginAssignment{Namespace: "ns", Pod: "missing"})
		},
		"invalid claim owner": func(s *PodResourceSnapshot, _ *IdentityFrame, _ *IdentityFrame) { s.ClaimReferences[0].Pod = "" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s, b, a := correlationFixture()
			mutate(&s, &b, &a)
			got, err := CorrelatePodResources(s, b, a, "node-uid", 5*time.Second)
			if err == nil || got != nil {
				t.Fatalf("accepted unproven observation: %+v %v", got, err)
			}
		})
	}
}
func TestCorrelatePodResourcesEmptyIsNoPositiveMatch(t *testing.T) {
	s, b, a := correlationFixture()
	s.PluginAssignments = nil
	s.ClaimReferences = nil
	got, err := CorrelatePodResources(s, b, a, "node-uid", 5*time.Second)
	if err != nil || len(got) != 0 {
		t.Fatalf("empty observation yielded %+v %v", got, err)
	}
}

func TestCorrelatePodResourcesRejectsUnexpectedNode(t *testing.T) {
	s, b, a := correlationFixture()
	if got, err := CorrelatePodResources(s, b, a, "different-node-uid", 5*time.Second); err == nil || got != nil {
		t.Fatalf("unexpected node accepted: %+v %v", got, err)
	}
}

func TestCorrelatePodResourcesPreservesDistinctOwners(t *testing.T) {
	s, b, a := correlationFixture()
	second := PodIdentity{Namespace: "ns", Name: "a", UID: "other-pod-uid", ResourceVersion: "rv/3", NodeName: "node"}
	b.Pods = append(b.Pods, second)
	a.Pods = append(a.Pods, second)
	s.PluginAssignments = append(s.PluginAssignments, PluginAssignment{Namespace: "ns", Pod: "a", Container: "worker", ResourceName: "nvidia.com/gpu", DeviceID: "opaque"})
	got, err := CorrelatePodResources(s, b, a, "node-uid", 5*time.Second)
	if err != nil || len(got) != 2 || got[0].UID != "other-pod-uid" || got[1].UID != "pod-uid" {
		t.Fatalf("distinct owners not retained in deterministic order: %+v %v", got, err)
	}
}
