package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

type liveStatusAuth struct {
	p       WorkloadPrincipal
	calls   int
	revoked bool
}

func (a *liveStatusAuth) Authenticate(context.Context, *http.Request) (WorkloadPrincipal, error) {
	a.calls++
	if a.revoked {
		return WorkloadPrincipal{}, errors.New("private resolver detail")
	}
	return a.p, nil
}

type liveStatusObserver func(context.Context, postgres.WorkloadDetails) (provider.NativeWorkloadObservation, error)

func (f liveStatusObserver) ObserveWorkload(ctx context.Context, d postgres.WorkloadDetails) (provider.NativeWorkloadObservation, error) {
	return f(ctx, d)
}

func TestNativeStatusReadRechecksAuthorizationAndJournal(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*liveStatusAuth, *testWorkloadReadAuthorizer, *testWorkloadReadRepository, *postgres.WorkloadDetails, *provider.NativeWorkloadObservation) error
		code   int
		state  string
	}{
		{"live observation", func(_ *liveStatusAuth, _ *testWorkloadReadAuthorizer, _ *testWorkloadReadRepository, _ *postgres.WorkloadDetails, _ *provider.NativeWorkloadObservation) error {
			return nil
		}, 200, "KUEUE_ADMITTED"},
		{"upstream unavailable", func(_ *liveStatusAuth, _ *testWorkloadReadAuthorizer, _ *testWorkloadReadRepository, _ *postgres.WorkloadDetails, _ *provider.NativeWorkloadObservation) error {
			return errors.New("private provider detail")
		}, 200, "UNKNOWN"},
		{"revoked identity", func(a *liveStatusAuth, _ *testWorkloadReadAuthorizer, _ *testWorkloadReadRepository, _ *postgres.WorkloadDetails, _ *provider.NativeWorkloadObservation) error {
			a.revoked = true
			return nil
		}, 401, ""},
		{"revoked project grant", func(a *liveStatusAuth, _ *testWorkloadReadAuthorizer, _ *testWorkloadReadRepository, _ *postgres.WorkloadDetails, _ *provider.NativeWorkloadObservation) error {
			a.p.ProjectIDs = []string{"other"}
			return nil
		}, 404, ""},
		{"different service", func(a *liveStatusAuth, _ *testWorkloadReadAuthorizer, _ *testWorkloadReadRepository, _ *postgres.WorkloadDetails, _ *provider.NativeWorkloadObservation) error {
			a.p.Service = "other"
			return nil
		}, 401, ""},
		{"policy revoked", func(_ *liveStatusAuth, a *testWorkloadReadAuthorizer, _ *testWorkloadReadRepository, _ *postgres.WorkloadDetails, _ *provider.NativeWorkloadObservation) error {
			a.err = errors.New("private authorization detail")
			return nil
		}, 403, ""},
		{"journal advanced", func(_ *liveStatusAuth, _ *testWorkloadReadAuthorizer, r *testWorkloadReadRepository, _ *postgres.WorkloadDetails, _ *provider.NativeWorkloadObservation) error {
			r.details.Workload.Version++
			return nil
		}, 200, "UNKNOWN"},
		{"operation changed without Workload version", func(_ *liveStatusAuth, _ *testWorkloadReadAuthorizer, r *testWorkloadReadRepository, _ *postgres.WorkloadDetails, _ *provider.NativeWorkloadObservation) error {
			r.details.Operations[1].Version++
			return nil
		}, 200, "UNKNOWN"},
		{"invalid provider state", func(_ *liveStatusAuth, _ *testWorkloadReadAuthorizer, _ *testWorkloadReadRepository, _ *postgres.WorkloadDetails, o *provider.NativeWorkloadObservation) error {
			o.State = "private provider detail"
			return nil
		}, 200, "UNKNOWN"},
		{"observer cannot modify original journal", func(_ *liveStatusAuth, _ *testWorkloadReadAuthorizer, _ *testWorkloadReadRepository, snapshot *postgres.WorkloadDetails, _ *provider.NativeWorkloadObservation) error {
			snapshot.Operations[1].ProviderID = "private provider detail"
			return nil
		}, 200, "KUEUE_ADMITTED"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p, authorizer, repo := newReadFixture()
			auth := &liveStatusAuth{p: p}
			var calls int
			observer := liveStatusObserver(func(ctx context.Context, d postgres.WorkloadDetails) (provider.NativeWorkloadObservation, error) {
				calls++
				if _, ok := ctx.Deadline(); !ok || d.Workload.TenantID != p.TenantID {
					t.Fatal("unbounded/out-of-scope observer")
				}
				o := provider.NativeWorkloadObservation{State: "KUEUE_ADMITTED", Source: "KUBERNETES", ObservedAt: "2026-12-23T06:00:00Z"}
				err := tt.change(auth, authorizer, repo, &d, &o)
				return o, err
			})
			h, err := NewWorkloadReadHandler(WorkloadReadDependencies{Authenticator: auth, Authorizer: authorizer, Repository: repo, Observer: observer})
			if err != nil {
				t.Fatal(err)
			}
			r := performWorkloadRead(h, http.MethodGet, "/api/v1/workloads/workload-read-001")
			if r.Code != tt.code || calls != 1 || auth.calls != 2 || strings.Contains(r.Body.String(), "private ") || strings.Contains(r.Body.String(), "provider-uid-secret") {
				t.Fatalf("status=%d auth=%d obs=%d body=%s", r.Code, auth.calls, calls, r.Body)
			}
			if tt.state != "" && (!strings.Contains(r.Body.String(), `"state":"`+tt.state+`"`) || r.Header().Get("Cache-Control") != "no-store") {
				t.Fatalf("status projection: %s", r.Body)
			}
			if tt.state == "" && strings.Contains(r.Body.String(), "native_observation") {
				t.Fatal("observation leaked on denial")
			}
		})
	}
}

func TestNativeStatusObserverNeverRunsForUnauthorizedScope(t *testing.T) {
	for _, corruptChild := range []bool{false, true} {
		p, authorizer, repo := newReadFixture()
		if corruptChild {
			repo.details.Operations[0].TenantID = "foreign"
		} else {
			authorizer.err = errors.New("denied")
		}
		h, err := NewWorkloadReadHandler(WorkloadReadDependencies{Authenticator: &liveStatusAuth{p: p}, Authorizer: authorizer, Repository: repo, Observer: liveStatusObserver(func(context.Context, postgres.WorkloadDetails) (provider.NativeWorkloadObservation, error) {
			t.Fatal("observer called on denied scope")
			return provider.NativeWorkloadObservation{}, nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		r := performWorkloadRead(h, http.MethodGet, "/api/v1/workloads/workload-read-001")
		if r.Code != 403 && r.Code != 500 {
			t.Fatalf("unexpected status %d", r.Code)
		}
	}
}
