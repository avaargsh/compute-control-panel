package httpapi

import (
	"maps"
	"slices"

	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
)

// Dependency calls receive detached views of the validated intent. Passing a
// struct by value alone would alias its nested pointers, slices and maps,
// allowing later selection or acceptance to diverge from the original digest.
func cloneWorkloadCreateIntent(request workloadintent.WorkloadCreateRequest) workloadintent.WorkloadCreateRequest {
	request.ComputeProfileRef = copyWorkloadIntentValue(request.ComputeProfileRef)
	request.Resources = copyWorkloadIntentValue(request.Resources)
	if request.Resources != nil {
		request.Resources.Accelerators = slices.Clone(request.Resources.Accelerators)
		request.Resources.Storage = copyWorkloadIntentValue(request.Resources.Storage)
	}
	request.Constraints = copyWorkloadIntentValue(request.Constraints)
	if request.Constraints != nil {
		request.Constraints.PoolSelector = maps.Clone(request.Constraints.PoolSelector)
		request.Constraints.MaxDurationSeconds = copyWorkloadIntentValue(request.Constraints.MaxDurationSeconds)
	}
	request.Authorization = copyWorkloadIntentValue(request.Authorization)
	return request
}

func cloneWorkloadDeleteIntent(request WorkloadDeleteRequest) WorkloadDeleteRequest {
	request.Authorization = copyWorkloadIntentValue(request.Authorization)
	return request
}

func cloneWorkloadIntentPrincipal(principal WorkloadPrincipal) WorkloadPrincipal {
	principal.ProjectIDs = slices.Clone(principal.ProjectIDs)
	return principal
}

func copyWorkloadIntentValue[T any](value *T) *T {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}
