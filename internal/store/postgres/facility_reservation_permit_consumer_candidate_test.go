package postgres

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/avaargsh/compute-control-panel/internal/pgtest"
)

func checkFacilityReservationPermitConsumerRoleCandidate(t *testing.T, ctx context.Context, admin *sql.DB, claim string, args []any) {
	t.Helper()

	consumerDDL, err := os.ReadFile("../../../migrations/candidates/facility_reservation_permit_consumer.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := pgtest.ExecCatalog(ctx, admin, string(consumerDDL)); err != nil {
		t.Fatalf("apply consumer role candidate: %v", err)
	}

	consumer := testFacilityRestrictedLogin(t, ctx, admin, "ccp_facility_consumer_candidate", "facility_consumer_")
	rawInsert := "INSERT INTO public.compute_facility_capacity_reservations " +
		"(allocation_id,workload_id,tenant_id,provider_id,desired_generation,create_operation_id," +
		"domain_id,kind,domain_revision,watts,evidence_digest,evidence_valid_until," +
		"qualification_evidence_type,qualification_revision,qualification_evidence_digest,qualification_valid_until,qualification_watts," +
		"topology_revision,topology_evidence_digest,topology_valid_until,topology_manifest_digest," +
		"telemetry_mode,telemetry_source_id,telemetry_key_digest,signed_request_digest,signed_approval_receipt,reserved_at) " +
		"VALUES ('forged-allocation','forged-workload','forged-tenant','forged-provider',1,'forged-create'," +
		"'forged-domain','POWER',1,1,'sha256:' || repeat('a',64),clock_timestamp()+interval '1 minute'," +
		"'REAL',1,'sha256:' || repeat('b',64),clock_timestamp()+interval '1 minute',1," +
		"1,'sha256:' || repeat('c',64),clock_timestamp()+interval '1 minute','sha256:' || repeat('d',64)," +
		"'FIXTURE','fixture-source','sha256:' || repeat('e',64),'sha256:' || repeat('f',64),'{}'::jsonb,clock_timestamp())"
	_, err = consumer.ExecContext(ctx, rawInsert)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55000" || !strings.Contains(pgErr.Message, "same-transaction permit claim") {
		t.Fatalf("consumer raw insert without claim was not denied by the row fence: %v", err)
	}

	var sessionMatches, inheritsWriter, canClaim, canReadPermits, canReadClaims bool
	var canIssue, canInsertClaims, canInsert, canUpdate, canDelete, canTruncate bool
	var canExecutePrivateLock, canExecutePrivateGuard, canUseExecutor bool
	err = consumer.QueryRowContext(ctx, "SELECT "+
		"session_user=current_user,"+
		"pg_has_role(current_user,'ccp_facility_writer_candidate','USAGE'),"+
		"has_function_privilege(current_user,'public.compute_facility_claim_reservation_permit(text,text,text,text,text,text,bigint,text,text,text,text)','EXECUTE'),"+
		"has_function_privilege(current_user,'public.compute_facility_lock_permit_authority(public.compute_facility_reservation_permits)','EXECUTE'),"+
		"has_function_privilege(current_user,'public.compute_facility_permit_txn_guard()','EXECUTE'),"+
		"has_table_privilege(current_user,'public.compute_facility_reservation_permits','SELECT'),"+
		"has_table_privilege(current_user,'public.compute_facility_reservation_permit_claims','SELECT'),"+
		"has_table_privilege(current_user,'public.compute_facility_reservation_permits','INSERT'),"+
		"has_table_privilege(current_user,'public.compute_facility_reservation_permit_claims','INSERT'),"+
		"has_any_column_privilege(current_user,'public.compute_facility_capacity_reservations','INSERT'),"+
		"has_table_privilege(current_user,'public.compute_facility_capacity_reservations','UPDATE'),"+
		"has_table_privilege(current_user,'public.compute_facility_capacity_reservations','DELETE'),"+
		"has_table_privilege(current_user,'public.compute_facility_capacity_reservations','TRUNCATE'),"+
		"pg_has_role(current_user,'ccp_facility_permit_executor_candidate','USAGE')").Scan(
		&sessionMatches, &inheritsWriter, &canClaim, &canExecutePrivateLock, &canExecutePrivateGuard,
		&canReadPermits, &canReadClaims, &canIssue, &canInsertClaims, &canInsert, &canUpdate,
		&canDelete, &canTruncate, &canUseExecutor)
	if err != nil {
		t.Fatal(err)
	}
	if !sessionMatches || !inheritsWriter || !canClaim || canExecutePrivateLock || canExecutePrivateGuard ||
		canReadPermits || canReadClaims || canIssue || canInsertClaims || !canInsert ||
		canUpdate || canDelete || canTruncate || canUseExecutor {
		t.Fatalf("consumer privileges: session=%v writer=%v claim=%v private_lock=%v private_guard=%v permits_read=%v claims_read=%v issue=%v claims_insert=%v insert=%v update=%v delete=%v truncate=%v executor_role=%v",
			sessionMatches, inheritsWriter, canClaim, canExecutePrivateLock, canExecutePrivateGuard,
			canReadPermits, canReadClaims, canIssue, canInsertClaims, canInsert, canUpdate,
			canDelete, canTruncate, canUseExecutor)
	}

	tx, err := consumer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, claim, args...); err != nil {
		_ = tx.Rollback()
		t.Fatalf("restricted consumer could not claim a verifier-issued permit: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var claims int
	if err := admin.QueryRowContext(ctx, "SELECT count(*) FROM public.compute_facility_reservation_permit_claims").Scan(&claims); err != nil || claims != 0 {
		t.Fatalf("consumer rollback leaked claims=%d err=%v", claims, err)
	}

	t.Log("facility_reservation_permit_consumer_role=PASS postgres=real login=restricted raw_insert=denied claim=only permit_read=denied claim_read=denied writer_authority=locked production=false")
}
