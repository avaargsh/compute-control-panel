package gpuobservation

import (
	"context"
	"errors"
)

// FailureStage identifies the trusted collection boundary that failed. The
// original cause is kept for internal errors.Is/As, never for CLI diagnostics.
type FailureStage string

const (
	FailureLocalConfig    FailureStage = "GPU_LOCAL_CONFIG"
	FailurePlatform       FailureStage = "GPU_PLATFORM_UNSUPPORTED"
	FailureScopeConfig    FailureStage = "GPU_SCOPE_CONFIG"
	FailureSocketConfig   FailureStage = "GPU_SOCKET_CONFIG"
	FailureAPIConfig      FailureStage = "GPU_API_CONFIG"
	FailureIdentityBefore FailureStage = "GPU_IDENTITY_BEFORE"
	FailureNVML           FailureStage = "GPU_NVML_FAILED"
	FailureSMI            FailureStage = "GPU_SMI_FAILED"
	FailureMetaXSMI       FailureStage = "GPU_METAX_SMI_FAILED"
	FailureMetaXConfig    FailureStage = "GPU_METAX_CONFIG"
	FailureMismatch       FailureStage = "GPU_INVENTORY_MISMATCH"
	FailurePodResources   FailureStage = "GPU_PODRESOURCES_FAILED"
	FailureIdentityAfter  FailureStage = "GPU_IDENTITY_AFTER"
	FailureConflict       FailureStage = "GPU_IDENTITY_CONFLICT"
)

type collectionFailure struct {
	stage FailureStage
	cause error
}

func (e *collectionFailure) Error() string { return e.cause.Error() }
func (e *collectionFailure) Unwrap() error { return e.cause }

// MarkFailure adds a trusted stage without discarding the underlying cause.
func MarkFailure(stage FailureStage, err error) error {
	if err == nil {
		return nil
	}
	return &collectionFailure{stage: stage, cause: err}
}

// PublicFailure returns fixed, actionable diagnostics only. Never serialize a
// raw collector, HTTP or socket error at the CLI boundary; those may contain
// host UUIDs, quantities, file paths, addresses or upstream error bodies.
func PublicFailure(err error) (code, hint string) {
	var failure *collectionFailure
	if errors.As(err, &failure) {
		switch failure.stage {
		case FailureLocalConfig:
			return string(failure.stage), "check distinct clean absolute executable paths and the independently recorded expected GPU UUID set"
		case FailurePlatform:
			return string(failure.stage), "scoped Node GPU observation requires Linux"
		case FailureScopeConfig:
			return string(failure.stage), "scoped Node GPU observation requires fixed identity and clean absolute socket path"
		case FailureSocketConfig:
			return string(failure.stage), "PodResources endpoint is not a filesystem socket"
		case FailureAPIConfig:
			return string(failure.stage), "check the configured Kubernetes HTTPS origin, CA and token files"
		case FailureIdentityBefore:
			return string(failure.stage), "check pinned Node identity, API connectivity and approved read-only scope before collection"
		case FailureNVML:
			return string(failure.stage), "check the trusted NVML helper built from this candidate, driver availability and bounded output"
		case FailureSMI:
			return string(failure.stage), "check the trusted nvidia-smi executable, driver availability and bounded output"
		case FailureMetaXConfig:
			return string(failure.stage), "check the independently recorded CCP_METAX_EXPECTED_BINDINGS BDF,function,UUID tuples"
		case FailureMetaXSMI:
			return string(failure.stage), "check the trusted absolute mx-smi executable, supported list format, driver availability and bounded output"
		case FailureMismatch:
			return string(failure.stage), "compare the independent expected UUID set and total memory across both collectors; no inventory was published"
		case FailurePodResources:
			return string(failure.stage), "check the protected local kubelet PodResources socket, root peer and v1 List response"
		case FailureIdentityAfter:
			return string(failure.stage), "recheck pinned Node identity and approved read-only scope after collection; no partial inventory was published"
		case FailureConflict:
			return string(failure.stage), "identity, revision, scope or observation interval was inconsistent; collect again only after checking the binding"
		}
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "GPU_COLLECTION_CANCELLED", "collection was cancelled; no complete inventory was published"
	case errors.Is(err, context.DeadlineExceeded):
		return "GPU_COLLECTION_TIMEOUT", "collection exceeded its bounded time; check the configured sources"
	default:
		return "GPU_OBSERVATION_FAILED", "observation could not be completed; check the configured sources"
	}
}
