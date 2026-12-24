package provider

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// This uses the existing migration and restricted binding login. It verifies
// durable CREATE identity recovery, not persistence of the capacity charge.
func TestPostgresPinnedKueueCapacityReservation(t *testing.T) {
	admin := openProviderPostgresDB(t)
	if !postgresCurrentUserIsSuperuser(t, admin) {
		t.Skip("requires disposable PostgreSQL superuser to provision a restricted login")
	}
	role := kueueTestIdent(t, "ccp_kcapacity_")
	createKueueBindingRole(t, admin, role)
	grantKueueBindingPrivileges(t, admin, role)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	first, db, err := OpenDurablePostgresKueueJobBindingStore(ctx,
		kueueBindingDSN(t, role, kueueBindingTestPassword, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	req := uniqueKueueRequest(t)
	source, mapping, _, _ := pinnedCapacityFixture(t)
	j := &source.Binding.Job
	j.TenantID, j.JobTenantID = req.TenantID, req.TenantID
	j.WorkloadID, j.JobWorkloadID = req.WorkloadID, req.WorkloadID
	j.DesiredGeneration, j.JobDesiredGeneration = req.DesiredGeneration, req.DesiredGeneration
	suffix := strings.TrimPrefix(req.OperationID, "op-")
	j.Job.Name, j.Job.UID = "job-"+suffix, "uid-"+suffix
	j.KueueOwnerJobUID, j.PodOwnerJobUID = j.Job.UID, j.Job.UID
	namespace := j.Job.Namespace
	var zero KueuePinnedCapacityReservation
	if got, err := AdvancePinnedKueueCapacityReservation(ctx, first, namespace, req, zero, source, mapping, 1); !errors.Is(err, ErrOperationConflict) || got != zero {
		t.Fatalf("missing CREATE pin accepted: %+v %v", got, err)
	}
	if err := first.PutCreatePin(namespace, req, j.Job.Name, j.Job.UID); err != nil {
		t.Fatal(err)
	}
	prior, err := AdvancePinnedKueueCapacityReservation(ctx, first, namespace, req, zero, source, mapping, 1)
	if err != nil || prior.Reservation.ReservedBytes != 24<<30 || prior.CreatePin.Request != req {
		t.Fatalf("initial durable pin: %+v %v", prior, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, db2, err := OpenDurablePostgresKueueJobBindingStore(ctx,
		kueueBindingDSN(t, role, kueueBindingTestPassword, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	if got, err := AdvancePinnedKueueCapacityReservation(ctx, reopened, namespace, req, prior, source, mapping, 1); err != nil || got != prior {
		t.Fatalf("pin recovery/replay: %+v %v", got, err)
	}
	stale := req
	stale.ProviderID = "other-provider"
	if got, err := AdvancePinnedKueueCapacityReservation(ctx, reopened, namespace, stale, prior, source, mapping, 2); !errors.Is(err, ErrOperationConflict) || got != prior {
		t.Fatalf("different CREATE request reused pin: %+v %v", got, err)
	}
	successor := source
	successor.Binding.Job.Job.UID = "successor"
	successor.Binding.Job.KueueOwnerJobUID = "successor"
	successor.Binding.Job.PodOwnerJobUID = "successor"
	if got, err := AdvancePinnedKueueCapacityReservation(ctx, reopened, namespace, req, prior, successor, mapping, 2); !errors.Is(err, ErrOperationConflict) || got != prior {
		t.Fatalf("same-name successor accepted: %+v %v", got, err)
	}
	if got, err := AdvancePinnedKueueCapacityReservation(ctx, first, namespace, req, prior, source, mapping, 2); err == nil || got != prior {
		t.Fatalf("closed database treated as success: %+v %v", got, err)
	}
	t.Log("kueue_capacity_pin=PASS postgres=real restricted_login=true reconnect=true replay=unchanged unknown=preserved capacity_persisted=false")
}
