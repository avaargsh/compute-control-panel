package httpapi

import (
	"context"
	"testing"
)

func TestWorkloadAuthorizationCorrelationScope(t *testing.T) {
	base, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, ok := WorkloadAuthorizationCorrelation(nil); ok {
		t.Fatal("nil context supplied correlation")
	}
	if _, ok := WorkloadAuthorizationCorrelation(base); ok {
		t.Fatal("unbound context supplied correlation")
	}
	first := withWorkloadAuthorizationCorrelation(base, "workload-create:original")
	replay := withWorkloadAuthorizationCorrelation(base, "workload-create:original")
	changed := withWorkloadAuthorizationCorrelation(first, "workload-delete:other")
	for _, tc := range []struct {
		ctx  context.Context
		want string
	}{
		{first, "workload-create:original"},
		{replay, "workload-create:original"},
		{changed, "workload-delete:other"},
	} {
		if got, ok := WorkloadAuthorizationCorrelation(tc.ctx); !ok || got != tc.want {
			t.Fatalf("correlation = %q, %t; want %q", got, ok, tc.want)
		}
	}
	if _, ok := WorkloadAuthorizationCorrelation(withWorkloadAuthorizationCorrelation(first, "")); ok {
		t.Fatal("empty correlation accepted")
	}
	if _, ok := WorkloadAuthorizationCorrelation(base); ok {
		t.Fatal("correlation escaped child context")
	}
	cancel()
	if first.Err() != context.Canceled || replay.Err() != context.Canceled || changed.Err() != context.Canceled {
		t.Fatal("correlation context lost cancellation")
	}
}
