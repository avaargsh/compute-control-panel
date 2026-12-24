package httpapi

import (
	"reflect"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
)

func TestWorkloadIntentCopiesDetachMutableFields(t *testing.T) {
	storage, duration := "1Gi", 60
	request := workloadintent.WorkloadCreateRequest{
		ComputeProfileRef: &workloadintent.WorkloadComputeProfileRef{ID: "profile", Revision: "3"},
		Resources: &workloadintent.WorkloadResourcesRequest{
			CPU: "2", Memory: "8Gi", Storage: &storage,
			Accelerators: []workloadintent.WorkloadAcceleratorRequest{{Vendor: "nvidia", Model: "H100", Count: 1}},
		},
		Constraints:   &workloadintent.WorkloadConstraintsRequest{PoolSelector: map[string]string{"pool": "original"}, MaxDurationSeconds: &duration},
		Authorization: &workloadintent.WorkloadAuthorizationRequest{PermitRef: "original"},
	}
	// A synthetic struct exercises both optional branches; real HTTP requests
	// still require exactly one profile or resources object.
	copy := cloneWorkloadCreateIntent(request)
	if !reflect.DeepEqual(request, copy) {
		t.Fatal("copy changed original values")
	}
	copy.ComputeProfileRef.Revision = "other"
	copy.Resources.CPU = "8"
	copy.Resources.Accelerators[0].Count = 2
	*copy.Resources.Storage = "9Gi"
	copy.Constraints.PoolSelector["pool"] = "other"
	*copy.Constraints.MaxDurationSeconds = 90
	copy.Authorization.PermitRef = "other"
	if request.ComputeProfileRef.Revision != "3" || request.Resources.CPU != "2" ||
		request.Resources.Accelerators[0].Count != 1 || *request.Resources.Storage != "1Gi" ||
		request.Constraints.PoolSelector["pool"] != "original" || *request.Constraints.MaxDurationSeconds != 60 ||
		request.Authorization.PermitRef != "original" {
		t.Fatal("dependency copy mutated the original authorized intent")
	}
	if got := cloneWorkloadCreateIntent(workloadintent.WorkloadCreateRequest{}); !reflect.DeepEqual(got, workloadintent.WorkloadCreateRequest{}) {
		t.Fatal("copy changed absent optional values")
	}
	principal := WorkloadPrincipal{ProjectIDs: []string{"project"}}
	principalCopy := cloneWorkloadIntentPrincipal(principal)
	principalCopy.ProjectIDs[0] = "other"
	if principal.ProjectIDs[0] != "project" {
		t.Fatal("dependency mutated original principal grants")
	}
	deleteRequest := WorkloadDeleteRequest{Authorization: request.Authorization}
	deleteCopy := cloneWorkloadDeleteIntent(deleteRequest)
	deleteCopy.Authorization.PermitRef = "other"
	if deleteRequest.Authorization.PermitRef != "original" {
		t.Fatal("delete authorization proof aliased original")
	}
}
