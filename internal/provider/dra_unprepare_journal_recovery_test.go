package provider

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestRecoverRecordedDRAUnpreparePostgres(t *testing.T) {
	admin := openProviderPostgresDB(t)
	if !postgresCurrentUserIsSuperuser(t, admin) {
		t.Fatal("disposable PostgreSQL superuser required to seed independently authorized key")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dsn := kueueBindingDSN(t, draReceiptIngestRole, draReceiptIngestCITestPassword, "")
	j, db, err := OpenRestrictedDRAUnprepareReceiptJournal(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	v, receipt, now := liveJournalReceiptFixture(t)
	candidate := releaseCandidateFixture()
	ref := DRARecordedReceiptReference{
		TenantID: candidate.Delete.TenantID, ProviderID: candidate.Delete.ProviderID,
		AllocationID: candidate.Create.AllocationID, ClusterID: receipt.Event.ClusterID,
		Namespace: receipt.Event.ClaimNamespace, SourceID: receipt.Event.SourceID, EventID: receipt.Event.EventID,
	}
	assertRejected := func(t *testing.T, reader *DRAUnprepareReceiptJournal, key DRARecordedReceiptReference, want error) {
		t.Helper()
		signed, verifier, asOf, err := reader.RecoverRecordedDRAUnprepare(ctx, key)
		if !errors.Is(err, want) || verifier != nil || !asOf.IsZero() || signed.Event != (DRAUnprepareEvent{}) || signed.Signature != nil {
			t.Fatalf("recovery did not fail closed: %v", err)
		}
	}
	t.Run("missing_receipt", func(t *testing.T) {
		assertRejected(t, j, ref, ErrDRAReceiptNotRecorded)
	})
	t.Run("unchecked_role_denied", func(t *testing.T) {
		unchecked, err := NewDRAUnprepareReceiptJournal(admin)
		if err != nil {
			t.Fatal(err)
		}
		assertRejected(t, unchecked, ref, ErrDRAReceiptJournalRole)
	})
	seedTrustedDRAReceiptSource(t, admin, v, receipt, candidate)
	if fresh, err := j.VerifyAndRecord(ctx, v, candidate, receipt, now); err != nil || !fresh {
		t.Fatalf("record: %v %v", fresh, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// Reopen a fresh restricted connection pool; no cached envelope/verifier
	// is used by the recovery reader.
	reopened, freshDB, err := OpenRestrictedDRAUnprepareReceiptJournal(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer freshDB.Close()
	t.Run("restart_exact_receipt", func(t *testing.T) {
		signed, verifier, asOf, err := reopened.RecoverRecordedDRAUnprepare(ctx, ref)
		if err != nil || signed.Event != receipt.Event || !bytes.Equal(signed.Signature, receipt.Signature) ||
			verifier == nil || asOf.IsZero() || verifier.VerifySignedEnvelope(signed, asOf) != nil {
			t.Fatalf("durable recovery: %v", err)
		}
		tx, err := admin.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := RequireRecordedDRAUnprepareReceipt(ctx, tx, verifier, candidate, signed, asOf); err != nil {
			t.Fatalf("recovered envelope cannot pass same-transaction preflight: %v", err)
		}
	})
	t.Run("wrong_route_scope", func(t *testing.T) {
		for _, field := range []string{"tenant", "provider", "allocation", "cluster", "namespace", "source", "event"} {
			t.Run(field, func(t *testing.T) {
				bad := ref
				switch field {
				case "tenant":
					bad.TenantID += "-other"
				case "provider":
					bad.ProviderID += "-other"
				case "allocation":
					bad.AllocationID += "-other"
				case "cluster":
					bad.ClusterID += "-other"
				case "namespace":
					bad.Namespace += "-other"
				case "source":
					bad.SourceID += "-other"
				case "event":
					bad.EventID += "-other"
				}
				assertRejected(t, reopened, bad, ErrDRAReceiptNotRecorded)
			})
		}
	})
	t.Run("forged_record_payload", func(t *testing.T) {
		// Insert a separate malformed device epoch through the evidence-only
		// LOGIN, not UPDATE/DELETE the immutable real record. A canonical hash
		// matching the Go-decoded struct is insufficient if JSON has extra data.
		forged := receipt
		forged.Event.EventID += "-forged"
		forged.Event.PodUID += "-forged"
		record := draReceiptJournalRecord{
			Release: ReleaseEvidenceCorrelation{TenantID: ref.TenantID, ProviderID: ref.ProviderID, AllocationID: ref.AllocationID},
			Event:   forged.Event, Signature: make([]byte, ed25519.SignatureSize),
		}
		record.Release.Pod = KubernetesResourceRef{UID: forged.Event.PodUID}
		record.Release.Claim = KubernetesResourceRef{UID: forged.Event.ClaimUID, Namespace: forged.Event.ClaimNamespace, Name: forged.Event.ClaimName}
		record.Release.Device = forged.Event.AllocatedDevice
		raw, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		device, err := json.Marshal(forged.Event.AllocatedDevice)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := freshDB.ExecContext(ctx, `INSERT INTO public.dra_unprepare_receipt_journal
			(cluster_id,source_id,event_id,driver,tenant_id,provider_id,allocation_id,claim_uid,pod_uid,allocated_claim_resource_version,device_digest,record_digest,record_payload,completed_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13::jsonb || '{"unexpected":true}'::jsonb,$14)`,
			ref.ClusterID, ref.SourceID, forged.Event.EventID, forged.Event.Driver, ref.TenantID, ref.ProviderID, ref.AllocationID,
			forged.Event.ClaimUID, forged.Event.PodUID, forged.Event.AllocatedClaimResourceVersion,
			draJournalDigest("CCP:DRA:device-epoch:v1\n", device), draJournalDigest("CCP:DRA:journal-record:v1\n", raw), raw, forged.Event.CompletedAt); err != nil {
			t.Fatal(err)
		}
		bad := ref
		bad.EventID = forged.Event.EventID
		assertRejected(t, reopened, bad, ErrDRAReceiptNotRecorded)
	})
	t.Run("revoked_signer", func(t *testing.T) {
		if _, err := admin.ExecContext(ctx, `INSERT INTO public.dra_unprepare_source_revocations(cluster_id,source_id,key_id,reason) VALUES($1,$2,$3,'recovery fixture revoked')`,
			ref.ClusterID, ref.SourceID, receipt.Event.KeyID); err != nil {
			t.Fatal(err)
		}
		assertRejected(t, reopened, ref, ErrDRAReceiptSourceUntrusted)
	})
}
