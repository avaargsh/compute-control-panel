package gpuobservation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestPublicFailureAllowlistAndRedaction(t *testing.T) {
	private := errors.New("PRIVATE_UUID PRIVATE_PATH PRIVATE_TOKEN PRIVATE_RESPONSE")
	for _, stage := range []FailureStage{
		FailureLocalConfig, FailureScopeConfig, FailurePlatform, FailureSocketConfig, FailureAPIConfig,
		FailureIdentityBefore, FailureNVML, FailureSMI, FailureMismatch, FailurePodResources,
		FailureIdentityAfter, FailureConflict,
	} {
		err := fmt.Errorf("internal detail: %w", MarkFailure(stage, private))
		if !errors.Is(err, private) {
			t.Fatalf("lost original cause at %s", stage)
		}
		code, hint := PublicFailure(err)
		if code != string(stage) || hint == "" || strings.Contains(code+hint, "PRIVATE_") {
			t.Fatalf("bad public diagnostic at %s", stage)
		}
	}
	for _, tc := range []struct {
		err  error
		code string
	}{
		{private, "GPU_OBSERVATION_FAILED"},
		{MarkFailure("PRIVATE_STAGE", private), "GPU_OBSERVATION_FAILED"},
		{context.DeadlineExceeded, "GPU_COLLECTION_TIMEOUT"},
		{context.Canceled, "GPU_COLLECTION_CANCELLED"},
		{nil, "GPU_OBSERVATION_FAILED"},
	} {
		code, hint := PublicFailure(tc.err)
		if code != tc.code || hint == "" || strings.Contains(code+hint, "PRIVATE_") {
			t.Fatalf("unexpected public fallback %q", code)
		}
	}
	if MarkFailure(FailureNVML, nil) != nil {
		t.Fatal("nil cause must remain nil")
	}
}
