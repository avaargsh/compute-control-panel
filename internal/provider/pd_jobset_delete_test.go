package provider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

type pdJobSetDeleteAPI struct {
	mu                  sync.Mutex
	obj                 map[string]any
	deletedObject       map[string]any
	deleteCalls         int
	deleteStatus        int
	loseDeleteReply     bool
	lastUID             string
	lastResourceVersion string
	lastPropagation     string
}

func clonePDJobSetDeleteObject(in map[string]any) map[string]any {
	raw, _ := json.Marshal(in)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

func (s *pdJobSetDeleteAPI) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	const itemPrefix = "/apis/jobset.x-k8s.io/v1alpha2/namespaces/tenant-a/jobsets/"
	const collectionPath = "/apis/jobset.x-k8s.io/v1alpha2/namespaces/tenant-a/jobsets"

	switch r.Method {
	case http.MethodGet:
		if !strings.HasPrefix(r.URL.Path, itemPrefix) || s.obj == nil {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(clonePDJobSetDeleteObject(s.obj))
	case http.MethodPost:
		if r.URL.Path != collectionPath {
			http.NotFound(w, r)
			return
		}
		if s.obj != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		var obj map[string]any
		if json.NewDecoder(r.Body).Decode(&obj) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		meta := obj["metadata"].(map[string]any)
		meta["uid"] = "real-uid"
		meta["resourceVersion"] = "57"
		meta["generation"] = float64(1)
		obj["status"] = map[string]any{"executionAttempts": nil}
		s.obj = obj
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(clonePDJobSetDeleteObject(obj))
	case http.MethodDelete:
		if !strings.HasPrefix(r.URL.Path, itemPrefix) || s.obj == nil {
			http.NotFound(w, r)
			return
		}
		var options struct {
			PropagationPolicy string `json:"propagationPolicy"`
			Preconditions     struct {
				UID             string `json:"uid"`
				ResourceVersion string `json:"resourceVersion"`
			} `json:"preconditions"`
		}
		if json.NewDecoder(r.Body).Decode(&options) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		meta := s.obj["metadata"].(map[string]any)
		uid, _ := meta["uid"].(string)
		rv, _ := meta["resourceVersion"].(string)
		if options.Preconditions.UID != uid || options.Preconditions.ResourceVersion != rv {
			w.WriteHeader(http.StatusConflict)
			return
		}
		s.deleteCalls++
		s.lastUID = options.Preconditions.UID
		s.lastResourceVersion = options.Preconditions.ResourceVersion
		s.lastPropagation = options.PropagationPolicy
		if s.deleteStatus != 0 {
			w.WriteHeader(s.deleteStatus)
			return
		}
		s.deletedObject = clonePDJobSetDeleteObject(s.obj)
		s.obj = nil
		if s.loseDeleteReply {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{\"apiVersion\":\"v1\",\"kind\":\"Status\",\"status\":\"Success\"}"))
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *pdJobSetDeleteAPI) setExecutionAttempts(attempts int32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := s.obj["status"].(map[string]any)
	status["executionAttempts"] = float64(attempts)
}

func (s *pdJobSetDeleteAPI) setGeneration(generation int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta := s.obj["metadata"].(map[string]any)
	if generation == 0 {
		delete(meta, "generation")
		return
	}
	meta["generation"] = float64(generation)
}

func (s *pdJobSetDeleteAPI) removeStatus() {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.obj, "status")
}

func (s *pdJobSetDeleteAPI) removeReplicatedJobStatus() {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := s.obj["status"].(map[string]any)
	delete(status, "replicatedJobsStatus")
}

func (s *pdJobSetDeleteAPI) setActiveJobs(active int32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := s.obj["status"].(map[string]any)
	status["replicatedJobsStatus"] = []any{
		map[string]any{"name": "prefill", "active": float64(active), "suspended": float64(2)},
		map[string]any{"name": "decode", "active": float64(0), "suspended": float64(3)},
	}
}

func (s *pdJobSetDeleteAPI) setSuspendedJobs(prefill, decode int32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := s.obj["status"].(map[string]any)
	status["replicatedJobsStatus"] = []any{
		map[string]any{"name": "prefill", "active": float64(0), "suspended": float64(prefill)},
		map[string]any{"name": "decode", "active": float64(0), "suspended": float64(decode)},
	}
}

func (s *pdJobSetDeleteAPI) plantSuccessor() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.obj = clonePDJobSetDeleteObject(s.deletedObject)
	if s.obj == nil {
		return
	}
	meta := s.obj["metadata"].(map[string]any)
	meta["uid"] = "successor-uid"
	meta["resourceVersion"] = "58"
}

func (s *pdJobSetDeleteAPI) snapshot() (int, string, string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deleteCalls, s.lastUID, s.lastResourceVersion, s.lastPropagation
}

type pdJobSetDeleteFailingStore struct {
	KueueJobBindingStore
}

func (s pdJobSetDeleteFailingStore) PutDeleteTombstone(string, Request, string, string, bool) error {
	return errors.New("injected tombstone write failure")
}

func newPDJobSetDeleteAdapter(
	t *testing.T,
	api *pdJobSetDeleteAPI,
	bindings KueueJobBindingStore,
	plan PDJobSetPlan,
) (*PDJobSetAdapter, *PDJobSetAdapter, *httptest.Server) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(api.serve))
	client := server.Client()
	client.Timeout = 3 * time.Second
	createAdapter, err := NewPDJobSetAdapterWithBindings(server.URL, "tenant-a", "local-a", client, bindings, plan)
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	deleteAdapter, err := NewPDJobSetDeleteAdapterWithBindings(server.URL, "tenant-a", "local-a", client, bindings, plan)
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	return createAdapter, deleteAdapter, server
}

func pdJobSetDeleteTestRequest(plan PDJobSetPlan, create Request, uid string) Request {
	return Request{
		OperationID:       "pd-delete-operation-" + plan.IntentID,
		TenantID:          plan.TenantID,
		WorkloadID:        plan.WorkloadID,
		ProviderID:        plan.ProviderID,
		IdempotencyKey:    "pd-delete-" + plan.IntentID,
		RequestDigest:     create.RequestDigest,
		DesiredGeneration: plan.Generation,
		Kind:              operation.Delete,
		TargetResourceID:  "tenant-a/" + pdJobSetName(create),
		TargetResourceUID: uid,
	}
}

func createPDJobSetForDeleteTest(t *testing.T, adapter *PDJobSetAdapter, api *pdJobSetDeleteAPI, plan PDJobSetPlan) Request {
	t.Helper()
	create := pdJobSetTestRequest(plan)
	if _, err := adapter.Apply(context.Background(), create); err != nil {
		t.Fatalf("create pinned JobSet: %v", err)
	}
	api.setSuspendedJobs(int32(plan.PrefillReplicas), int32(plan.DecodeReplicas))
	return create
}

func TestPDJobSetDeleteUsesPinnedUIDAndForegroundPreconditions(t *testing.T) {
	plan := pdJobSetTestConfig()
	api := &pdJobSetDeleteAPI{}
	bindings := NewMemoryKueueJobBindingStore()
	createAdapter, deleteAdapter, server := newPDJobSetDeleteAdapter(t, api, bindings, plan)
	defer server.Close()

	create := createPDJobSetForDeleteTest(t, createAdapter, api, plan)
	remove := pdJobSetDeleteTestRequest(plan, create, "real-uid")
	ack, err := deleteAdapter.Apply(context.Background(), remove)
	if err != nil || ack.OperationID != remove.OperationID || ack.RequestDigest != remove.RequestDigest {
		t.Fatalf("delete acknowledgement: %+v %v", ack, err)
	}

	calls, uid, resourceVersion, propagation := api.snapshot()
	if calls != 1 || uid != "real-uid" || resourceVersion != "57" || propagation != "Foreground" {
		t.Fatalf("delete was not fenced by UID and resourceVersion: calls=%d uid=%q rv=%q propagation=%q",
			calls, uid, resourceVersion, propagation)
	}
	tombstone, ok, err := bindings.GetDeleteTombstone("tenant-a", remove)
	if err != nil || !ok || !tombstone.Acknowledged || tombstone.UID != "real-uid" {
		t.Fatalf("acknowledged delete tombstone: %+v ok=%v err=%v", tombstone, ok, err)
	}
	observed, err := deleteAdapter.Inspect(context.Background(), remove)
	if err != nil || observed.Result != operation.TargetAbsent ||
		observed.TargetResourceID != remove.TargetResourceID || observed.TargetResourceUID != remove.TargetResourceUID {
		t.Fatalf("delete inspection: %+v %v", observed, err)
	}
	if _, err := deleteAdapter.Apply(context.Background(), remove); err != nil {
		t.Fatalf("idempotent delete replay: %v", err)
	}
	if calls, _, _, _ := api.snapshot(); calls != 1 {
		t.Fatalf("replay repeated Kubernetes DELETE: %d", calls)
	}
}

func TestPDJobSetDeleteForegroundProgressIsNotTerminalConflict(t *testing.T) {
	plan := pdJobSetTestConfig()
	api := &pdJobSetDeleteAPI{}
	bindings := NewMemoryKueueJobBindingStore()
	createAdapter, deleteAdapter, server := newPDJobSetDeleteAdapter(t, api, bindings, plan)
	defer server.Close()
	create := createPDJobSetForDeleteTest(t, createAdapter, api, plan)
	remove := pdJobSetDeleteTestRequest(plan, create, "real-uid")
	if _, err := deleteAdapter.Apply(context.Background(), remove); err != nil {
		t.Fatal(err)
	}
	// Simulate the original object still waiting for foreground GC.
	api.mu.Lock()
	api.obj = clonePDJobSetDeleteObject(api.deletedObject)
	meta := api.obj["metadata"].(map[string]any)
	meta["deletionTimestamp"] = time.Now().UTC().Format(time.RFC3339)
	meta["finalizers"] = []string{"foregroundDeletion"}
	meta["resourceVersion"] = "58"
	api.mu.Unlock()
	obs, err := deleteAdapter.Inspect(context.Background(), remove)
	if err != nil || obs.Result != operation.OperationInProgress || obs.ResourceVersion != "58" ||
		obs.ReasonCode != "" || obs.TargetResourceUID != "" {
		t.Fatalf("foreground GC became terminal conflict: %+v %v", obs, err)
	}
	if calls, _, _, _ := api.snapshot(); calls != 1 {
		t.Fatalf("Inspect issued another DELETE: %d", calls)
	}
	api.plantSuccessor()
	obs, err = deleteAdapter.Inspect(context.Background(), remove)
	if err != nil || obs.Result != operation.ObservationConflict || obs.ReasonCode != "PD_JOBSET_UID_REPLACED" {
		t.Fatalf("successor incorrectly classified as pending deletion: %+v %v", obs, err)
	}
}

func TestPDJobSetDeleteRejectsMissingOrExecutedLifecycleEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*pdJobSetDeleteAPI)
	}{
		{name: "missing-kubernetes-generation", mutate: func(api *pdJobSetDeleteAPI) { api.setGeneration(0) }},
		{name: "spec-changed-and-restored-with-tracking-disabled", mutate: func(api *pdJobSetDeleteAPI) { api.setGeneration(3) }},
		{name: "missing-controller-status", mutate: func(api *pdJobSetDeleteAPI) { api.removeStatus() }},
		{name: "missing-replicated-job-status", mutate: func(api *pdJobSetDeleteAPI) { api.removeReplicatedJobStatus() }},
		{name: "execution-attempt-recorded", mutate: func(api *pdJobSetDeleteAPI) { api.setExecutionAttempts(0) }},
		{name: "active-child-job", mutate: func(api *pdJobSetDeleteAPI) { api.setActiveJobs(1) }},
		{name: "unsuspended-child-job", mutate: func(api *pdJobSetDeleteAPI) { api.setSuspendedJobs(1, 3) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := pdJobSetTestConfig()
			api := &pdJobSetDeleteAPI{}
			bindings := NewMemoryKueueJobBindingStore()
			createAdapter, deleteAdapter, server := newPDJobSetDeleteAdapter(t, api, bindings, plan)
			defer server.Close()
			create := createPDJobSetForDeleteTest(t, createAdapter, api, plan)
			tc.mutate(api)
			remove := pdJobSetDeleteTestRequest(plan, create, "real-uid")
			if _, err := deleteAdapter.Apply(context.Background(), remove); !errors.Is(err, ErrOperationConflict) {
				t.Fatalf("unsafe JobSet deletion was not rejected: %v", err)
			}
			if calls, _, _, _ := api.snapshot(); calls != 0 {
				t.Fatalf("unsafe JobSet reached Kubernetes DELETE: %d", calls)
			}
			if _, ok, err := bindings.GetDeleteTombstone("tenant-a", remove); err != nil || ok {
				t.Fatalf("unsafe delete wrote tombstone: ok=%v err=%v", ok, err)
			}
		})
	}
}

func TestPDJobSetDeleteRequiresOriginalCreatePinAndRejectsSuccessor(t *testing.T) {
	t.Run("missing-create-pin", func(t *testing.T) {
		plan := pdJobSetTestConfig()
		api := &pdJobSetDeleteAPI{}
		_, deleteAdapter, server := newPDJobSetDeleteAdapter(t, api, NewMemoryKueueJobBindingStore(), plan)
		defer server.Close()
		create := pdJobSetTestRequest(plan)
		remove := pdJobSetDeleteTestRequest(plan, create, "untrusted-uid")
		if _, err := deleteAdapter.Apply(context.Background(), remove); !errors.Is(err, ErrOperationConflict) {
			t.Fatalf("delete without original CREATE pin was accepted: %v", err)
		}
		if calls, _, _, _ := api.snapshot(); calls != 0 {
			t.Fatalf("unbound delete reached Kubernetes: %d", calls)
		}
	})

	t.Run("delete-adapter-has-no-create-authority", func(t *testing.T) {
		plan := pdJobSetTestConfig()
		api := &pdJobSetDeleteAPI{}
		_, deleteAdapter, server := newPDJobSetDeleteAdapter(t, api, NewMemoryKueueJobBindingStore(), plan)
		defer server.Close()
		create := pdJobSetTestRequest(plan)
		if _, err := deleteAdapter.Apply(context.Background(), create); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("cleanup adapter unexpectedly accepted CREATE: %v", err)
		}
		if _, err := deleteAdapter.Inspect(context.Background(), create); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("cleanup adapter unexpectedly inspected CREATE: %v", err)
		}
		api.mu.Lock()
		defer api.mu.Unlock()
		if api.obj != nil {
			t.Fatal("cleanup adapter created a JobSet")
		}
	})

	t.Run("staging-adapter-has-no-delete-authority", func(t *testing.T) {
		plan := pdJobSetTestConfig()
		api := &pdJobSetDeleteAPI{}
		bindings := NewMemoryKueueJobBindingStore()
		createAdapter, _, server := newPDJobSetDeleteAdapter(t, api, bindings, plan)
		defer server.Close()
		create := createPDJobSetForDeleteTest(t, createAdapter, api, plan)
		remove := pdJobSetDeleteTestRequest(plan, create, "real-uid")
		if _, err := createAdapter.Apply(context.Background(), remove); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("staging adapter unexpectedly accepted DELETE: %v", err)
		}
		if _, err := createAdapter.Inspect(context.Background(), remove); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("staging adapter unexpectedly inspected DELETE: %v", err)
		}
		if calls, _, _, _ := api.snapshot(); calls != 0 {
			t.Fatalf("staging adapter issued DELETE: %d", calls)
		}
	})

	t.Run("same-name-successor", func(t *testing.T) {
		plan := pdJobSetTestConfig()
		api := &pdJobSetDeleteAPI{}
		bindings := NewMemoryKueueJobBindingStore()
		createAdapter, deleteAdapter, server := newPDJobSetDeleteAdapter(t, api, bindings, plan)
		defer server.Close()
		create := createPDJobSetForDeleteTest(t, createAdapter, api, plan)
		api.mu.Lock()
		meta := api.obj["metadata"].(map[string]any)
		meta["uid"] = "successor-uid"
		meta["resourceVersion"] = "58"
		api.mu.Unlock()
		remove := pdJobSetDeleteTestRequest(plan, create, "real-uid")
		if _, err := deleteAdapter.Apply(context.Background(), remove); !errors.Is(err, ErrOperationConflict) {
			t.Fatalf("same-name successor was accepted: %v", err)
		}
		if calls, _, _, _ := api.snapshot(); calls != 0 {
			t.Fatalf("successor was deleted: %d", calls)
		}
	})
}

func TestPDJobSetDeleteLostAckRecoversAndNeverDeletesSuccessor(t *testing.T) {
	plan := pdJobSetTestConfig()
	api := &pdJobSetDeleteAPI{loseDeleteReply: true}
	bindings := NewMemoryKueueJobBindingStore()
	createAdapter, deleteAdapter, server := newPDJobSetDeleteAdapter(t, api, bindings, plan)
	defer server.Close()

	create := createPDJobSetForDeleteTest(t, createAdapter, api, plan)
	remove := pdJobSetDeleteTestRequest(plan, create, "real-uid")
	if _, err := deleteAdapter.Apply(context.Background(), remove); !errors.Is(err, ErrAcknowledgementLost) {
		t.Fatalf("lost DELETE acknowledgement was not kept UNKNOWN: %v", err)
	}
	if calls, _, _, _ := api.snapshot(); calls != 1 {
		t.Fatalf("first DELETE count = %d, want 1", calls)
	}
	tombstone, ok, err := bindings.GetDeleteTombstone("tenant-a", remove)
	if err != nil || !ok || tombstone.Acknowledged {
		t.Fatalf("lost acknowledgement tombstone: %+v ok=%v err=%v", tombstone, ok, err)
	}

	restarted, err := NewPDJobSetDeleteAdapterWithBindings(server.URL, "tenant-a", "local-a", server.Client(), bindings, plan)
	if err != nil {
		t.Fatal(err)
	}
	observed, err := restarted.Inspect(context.Background(), remove)
	if err != nil || observed.Result != operation.TargetAbsent ||
		observed.TargetResourceUID != "real-uid" {
		t.Fatalf("inspect after lost acknowledgement: %+v %v", observed, err)
	}
	if _, err := restarted.Apply(context.Background(), remove); err != nil {
		t.Fatalf("reconcile already-absent target: %v", err)
	}
	if calls, _, _, _ := api.snapshot(); calls != 1 {
		t.Fatalf("recovery repeated DELETE: %d", calls)
	}

	api.plantSuccessor()
	if _, err := restarted.Apply(context.Background(), remove); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("recovery deleted or adopted same-name successor: %v", err)
	}
	if calls, _, _, _ := api.snapshot(); calls != 1 {
		t.Fatalf("successor path issued another DELETE: %d", calls)
	}
}

func TestPDJobSetDeleteTombstoneMustPersistBeforeSideEffect(t *testing.T) {
	plan := pdJobSetTestConfig()
	api := &pdJobSetDeleteAPI{}
	base := NewMemoryKueueJobBindingStore()
	bindings := pdJobSetDeleteFailingStore{KueueJobBindingStore: base}
	createAdapter, deleteAdapter, server := newPDJobSetDeleteAdapter(t, api, bindings, plan)
	defer server.Close()

	create := createPDJobSetForDeleteTest(t, createAdapter, api, plan)
	remove := pdJobSetDeleteTestRequest(plan, create, "real-uid")
	if _, err := deleteAdapter.Apply(context.Background(), remove); !errors.Is(err, ErrAcknowledgementLost) {
		t.Fatalf("tombstone write failure was not fail-closed: %v", err)
	}
	if calls, _, _, _ := api.snapshot(); calls != 0 {
		t.Fatalf("DELETE ran before durable tombstone: %d", calls)
	}
	if _, ok, err := base.GetDeleteTombstone("tenant-a", remove); err != nil || ok {
		t.Fatalf("failed tombstone unexpectedly persisted: ok=%v err=%v", ok, err)
	}
}
