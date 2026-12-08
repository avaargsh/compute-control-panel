-- Private candidate commit fence. Apply only in a transaction on an empty
-- claim table. No runtime grants or public admission entry point; the private
-- transaction guard below has only a private claims read. The future writer
-- must still verify all signed evidence and lock the allocation and domains
-- before constructing the reservation rows.
LOCK TABLE public.compute_facility_reservation_permit_claims IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.compute_facility_reservation_permit_claims) THEN
        RAISE EXCEPTION 'facility permit commit fence requires empty claims' USING ERRCODE='55000';
    END IF;
END;
$$;
ALTER TABLE public.compute_facility_reservation_permit_claims
    ADD COLUMN claiming_xid XID8 NOT NULL DEFAULT pg_current_xact_id();

CREATE INDEX facility_permit_claim_xid_idx
    ON public.compute_facility_reservation_permit_claims (claiming_xid);

-- Row locks do not prevent same-transaction authority mutations, and
-- SET CONSTRAINTS can execute a deferred fence early. Once this transaction
-- claims a permit, separate authority writes and modifications of existing
-- holds must be performed in a different transaction. This is a conservative
-- candidate transaction shape, not a defense against a table owner who can
-- disable triggers or an arbitrary privileged SQL caller.
--
-- The trigger alone reads the private claims table. A narrowly scoped
-- SECURITY DEFINER is necessary so an ordinary authority writer without
-- receipt access can still update authority when it has no claim. No caller
-- receives EXECUTE or additional table privileges; the function uses static,
-- schema-qualified SQL and a fixed path.
CREATE FUNCTION public.compute_facility_permit_txn_guard() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,pg_temp AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.compute_facility_reservation_permit_claims c
               WHERE c.claiming_xid=pg_current_xact_id_if_assigned()) THEN
        RAISE EXCEPTION 'facility permit transaction is sealed' USING ERRCODE='55000';
    END IF;
    RETURN NULL;
END;
$$;
REVOKE ALL ON FUNCTION public.compute_facility_permit_txn_guard() FROM PUBLIC;
CREATE TRIGGER facility_permit_txn_guard BEFORE INSERT OR UPDATE OR DELETE OR TRUNCATE
    ON public.compute_workloads FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_permit_txn_guard();
CREATE TRIGGER facility_permit_txn_guard BEFORE INSERT OR UPDATE OR DELETE OR TRUNCATE
    ON public.compute_allocations FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_permit_txn_guard();
CREATE TRIGGER facility_permit_txn_guard BEFORE INSERT OR UPDATE OR DELETE OR TRUNCATE
    ON public.compute_operations FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_permit_txn_guard();
CREATE TRIGGER facility_permit_txn_guard BEFORE INSERT OR UPDATE OR DELETE OR TRUNCATE
    ON public.compute_outbox_events FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_permit_txn_guard();
CREATE TRIGGER facility_permit_txn_guard BEFORE INSERT OR UPDATE OR DELETE OR TRUNCATE
    ON public.compute_facility_mapping_approvals FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_permit_txn_guard();
CREATE TRIGGER facility_permit_txn_guard BEFORE INSERT OR UPDATE OR DELETE OR TRUNCATE
    ON public.compute_facility_signer_keys FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_permit_txn_guard();
CREATE TRIGGER facility_permit_txn_guard BEFORE INSERT OR UPDATE OR DELETE OR TRUNCATE
    ON public.compute_facility_capacity_domains FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_permit_txn_guard();
CREATE TRIGGER facility_permit_txn_guard BEFORE UPDATE OR DELETE OR TRUNCATE
    ON public.compute_facility_capacity_reservations FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_permit_txn_guard();

-- Never allow a later transaction to append rows against a spent claim.
-- The transaction ID is server-generated and the claims table is private.
CREATE FUNCTION public.compute_facility_permit_row_fence() RETURNS trigger
LANGUAGE plpgsql SECURITY INVOKER SET search_path=pg_catalog AS $$
BEGIN
    IF TG_OP='TRUNCATE' THEN
        IF EXISTS (SELECT 1 FROM public.compute_facility_reservation_permit_claims) THEN
            RAISE EXCEPTION 'facility permit receipts cannot be truncated' USING ERRCODE='23514';
        END IF;
        RETURN NULL;
    END IF;
    IF TG_OP='INSERT' THEN
        IF NOT EXISTS (SELECT 1 FROM public.compute_facility_reservation_permit_claims c
                       WHERE c.allocation_id=NEW.allocation_id AND c.claiming_xid=pg_current_xact_id()) THEN
            RAISE EXCEPTION 'facility reservation requires same-transaction permit claim' USING ERRCODE='55000';
        END IF;
        RETURN NEW;
    END IF;
    -- Commitment/release for linked rows is not yet defined. Preserve the
    -- whole receipt until that lifecycle is implemented, including if a
    -- caller forced deferred constraints early with SET CONSTRAINTS.
    IF EXISTS (SELECT 1 FROM public.compute_facility_reservation_permit_claims c
               WHERE c.allocation_id=OLD.allocation_id) THEN
        RAISE EXCEPTION 'facility permit receipt is immutable' USING ERRCODE='23514';
    END IF;
    IF TG_OP='UPDATE' THEN
        IF EXISTS (SELECT 1 FROM public.compute_facility_reservation_permit_claims c
                   WHERE c.allocation_id=NEW.allocation_id) THEN
            RAISE EXCEPTION 'facility permit receipt cannot be substituted' USING ERRCODE='23514';
        END IF;
        RETURN NEW;
    END IF;
    RETURN OLD;
END;
$$;
REVOKE ALL ON FUNCTION public.compute_facility_permit_row_fence() FROM PUBLIC;
CREATE TRIGGER facility_permit_row_fence BEFORE INSERT OR UPDATE OR DELETE
    ON public.compute_facility_capacity_reservations
    FOR EACH ROW EXECUTE FUNCTION public.compute_facility_permit_row_fence();
CREATE TRIGGER facility_permit_truncate_fence BEFORE TRUNCATE
    ON public.compute_facility_capacity_reservations
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_permit_row_fence();

-- Shared exact receipt and live authority checks. This is private: callers
-- must use either the trigger or the separate committed-claim check.
CREATE FUNCTION public.compute_facility_validate_reservation_permit(p_allocation_id TEXT) RETURNS TIMESTAMPTZ
LANGUAGE plpgsql SECURITY INVOKER SET search_path=pg_catalog AS $$
DECLARE
    c public.compute_facility_reservation_permit_claims%ROWTYPE;
    p public.compute_facility_reservation_permits%ROWTYPE;
    a public.compute_facility_mapping_approvals%ROWTYPE;
    n BIGINT;
    invalid BIGINT;
    demand_json TEXT;
    d RECORD;
    held NUMERIC;
    committed NUMERIC;
    checked_at TIMESTAMPTZ;
BEGIN
    SELECT * INTO STRICT c FROM public.compute_facility_reservation_permit_claims
        WHERE allocation_id=p_allocation_id;
    SELECT * INTO STRICT p FROM public.compute_facility_reservation_permits WHERE permit_id=c.permit_id;
    -- Defense in depth: the transaction guard rejects authority mutations
    -- after claiming. Still recheck the exact accepted authority at each
    -- deferred fence execution, before taking approval/domain locks.
    PERFORM public.compute_facility_lock_permit_authority(p);
    SELECT * INTO STRICT a FROM public.compute_facility_mapping_approvals WHERE facility_id=p.facility_id FOR SHARE;

    -- Go's v1 digest is compact JSON in struct-field order. The signed
    -- canonical mapping restricts domain IDs to this ASCII alphabet. Use C
    -- ordering explicitly, matching Go string comparison, and reject all
    -- other IDs rather than attempting ambiguous cross-language escaping.
    SELECT count(*),count(*) FILTER (WHERE
        r.domain_id COLLATE "C" !~ '^[A-Za-z0-9][A-Za-z0-9._:-]{0,255}$'
        OR ROW(r.workload_id,r.tenant_id,r.provider_id,r.desired_generation,r.create_operation_id,r.signed_request_digest)
            IS DISTINCT FROM ROW(p.workload_id,p.tenant_id,p.provider_id,p.desired_generation,p.create_operation_id,p.signed_request_digest)
        OR r.state<>'RESERVED' OR r.reserved_at<c.claimed_at OR r.reserved_at>=p.valid_until
        OR r.signed_approval_receipt->'signers' IS DISTINCT FROM p.signer_attributions
        OR ROW(r.signed_approval_receipt->>'facility_id',r.signed_approval_receipt->>'mapping_digest',
               r.signed_approval_receipt->>'topology_revision',r.signed_approval_receipt->>'topology_digest',
               r.signed_approval_receipt->>'authority_id',r.signed_approval_receipt->>'evidence_digest')
            IS DISTINCT FROM ROW(a.facility_id,a.mapping_digest,a.topology_revision,a.topology_digest,a.authority_id,a.approval_evidence_digest)
        OR (r.signed_approval_receipt->>'approved_at')::timestamptz IS DISTINCT FROM a.approved_at
        OR (r.signed_approval_receipt->>'valid_until')::timestamptz IS DISTINCT FROM a.valid_until),
        '{"Version":"ccp-facility-demand-set-v1","Demands":[' ||
        string_agg('{"Domain":{"ID":"' || r.domain_id || '","Kind":"' || r.kind ||
            '"},"Revision":' || r.domain_revision::text || ',"Watts":' || r.watts::text || '}', ','
            ORDER BY r.domain_id COLLATE "C",r.kind COLLATE "C") || ']}'
    INTO n,invalid,demand_json
    FROM public.compute_facility_capacity_reservations r WHERE r.allocation_id=p.allocation_id;
    IF n NOT BETWEEN 1 AND 64 OR invalid<>0 OR
       ('sha256:' || encode(sha256(convert_to(demand_json,'UTF8')),'hex')) IS DISTINCT FROM p.demand_set_digest THEN
        RAISE EXCEPTION 'facility permit requires exact complete reservation set' USING ERRCODE='55000';
    END IF;

    -- This final capacity check does not validate signed telemetry. It is
    -- an additional conservative fence, not a replacement for the existing
    -- verified Go admission checks. Require fresh READ COMMITTED accounting
    -- after acquiring each domain lock in canonical order.
    IF current_setting('transaction_isolation')<>'read committed' THEN
        RAISE EXCEPTION 'facility permit requires read committed accounting' USING ERRCODE='55000';
    END IF;
    FOR d IN SELECT b.*,r.domain_revision AS receipt_revision,r.evidence_digest AS receipt_evidence,
        r.evidence_valid_until AS receipt_until,r.qualification_revision AS receipt_qualification,
        r.qualification_evidence_digest AS receipt_qualification_evidence,
        r.qualification_valid_until AS receipt_qualification_until,r.qualification_watts AS receipt_qualification_watts
        FROM public.compute_facility_capacity_domains b
        JOIN public.compute_facility_capacity_reservations r USING(domain_id,kind)
        WHERE r.allocation_id=p.allocation_id
        ORDER BY b.domain_id COLLATE "C",b.kind COLLATE "C" FOR NO KEY UPDATE OF b
    LOOP
        SELECT COALESCE(sum(watts) FILTER (WHERE accounting_state<>'RELEASED'),0),
               COALESCE(sum(watts) FILTER (WHERE accounting_state='COMMITTED'),0)
        INTO held,committed FROM public.compute_facility_capacity_accounting
        WHERE domain_id=d.domain_id AND kind=d.kind;
        IF d.unmanaged_watts IS NULL OR d.actual_managed_watts IS NULL
           OR d.actual_managed_watts>committed
           OR held+d.unmanaged_watts+d.safety_margin_watts>d.operational_watts THEN
            RAISE EXCEPTION 'facility permit exceeds current domain capacity' USING ERRCODE='55000';
        END IF;
        IF d.qualification_state<>'QUALIFIED' OR d.qualification_evidence_type IS DISTINCT FROM 'REAL'
           OR ROW(d.revision,d.evidence_digest,d.valid_until,d.qualification_revision,d.qualification_evidence_digest,
                  d.qualification_valid_until,d.qualified_watts)
               IS DISTINCT FROM ROW(d.receipt_revision,d.receipt_evidence,d.receipt_until,d.receipt_qualification,
                  d.receipt_qualification_evidence,d.receipt_qualification_until,d.receipt_qualification_watts)
           OR clock_timestamp()>=LEAST(d.valid_until,d.qualification_valid_until) THEN
            RAISE EXCEPTION 'facility permit domain evidence not current' USING ERRCODE='55000';
        END IF;
    END LOOP;
    -- Recheck the four key windows after any domain-lock wait. The claim
    -- already pinned the registry locks, and the transaction guard seals
    -- same-transaction signer mutation even after an early constraint check.
    PERFORM public.compute_facility_lock_permit_signers(p);
    checked_at := clock_timestamp();
    IF a.revoked_at IS NOT NULL OR a.mapping_digest<>p.mapping_digest
       OR checked_at< GREATEST(p.issued_at,a.approved_at)
       OR checked_at>=LEAST(p.valid_until,a.valid_until)
       OR EXISTS (SELECT 1 FROM public.compute_facility_capacity_reservations r WHERE r.allocation_id=p.allocation_id
                  AND checked_at>=LEAST(r.evidence_valid_until,r.qualification_valid_until,r.topology_valid_until)) THEN
        RAISE EXCEPTION 'facility permit or receipt expired at commit fence' USING ERRCODE='55000';
    END IF;
    RETURN checked_at;
END;
$$;
REVOKE ALL ON FUNCTION public.compute_facility_validate_reservation_permit(TEXT) FROM PUBLIC;

CREATE FUNCTION public.compute_facility_permit_commit_fence() RETURNS trigger
LANGUAGE plpgsql SECURITY INVOKER SET search_path=pg_catalog AS $$
BEGIN
    PERFORM public.compute_facility_validate_reservation_permit(NEW.allocation_id);
    RETURN NULL;
END;
$$;
REVOKE ALL ON FUNCTION public.compute_facility_permit_commit_fence() FROM PUBLIC;
CREATE CONSTRAINT TRIGGER facility_permit_claim_complete AFTER INSERT
    ON public.compute_facility_reservation_permit_claims DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION public.compute_facility_permit_commit_fence();
CREATE CONSTRAINT TRIGGER facility_permit_reservation_complete AFTER INSERT
    ON public.compute_facility_capacity_reservations DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION public.compute_facility_permit_commit_fence();

-- A historical retry can confirm only the same immutable, durably spent
-- permit. It gains no current admission authority and must never create
-- a second claim. An in-flight transaction cannot report its own claim
-- as completed. Receipt equality is checked by the verified Go replay.
CREATE FUNCTION public.compute_facility_replay_reservation_permit(
    p_permit_id TEXT, p_facility_id TEXT, p_allocation_id TEXT, p_workload_id TEXT,
    p_tenant_id TEXT, p_provider_id TEXT, p_generation BIGINT, p_create_operation_id TEXT,
    p_signed_request_digest TEXT, p_mapping_digest TEXT, p_demand_set_digest TEXT
) RETURNS boolean
LANGUAGE sql SECURITY INVOKER SET search_path=pg_catalog AS $$
    SELECT EXISTS (
        SELECT 1 FROM public.compute_facility_reservation_permits p
        JOIN public.compute_facility_reservation_permit_claims c USING(permit_id,allocation_id)
        WHERE ROW(p.permit_id,p.facility_id,p.allocation_id,p.workload_id,p.tenant_id,p.provider_id,
                  p.desired_generation,p.create_operation_id,p.signed_request_digest,p.mapping_digest,p.demand_set_digest)
            = ROW(p_permit_id,p_facility_id,p_allocation_id,p_workload_id,p_tenant_id,p_provider_id,
                  p_generation,p_create_operation_id,p_signed_request_digest,p_mapping_digest,p_demand_set_digest)
          AND c.claiming_xid IS DISTINCT FROM pg_current_xact_id_if_assigned()
          AND EXISTS (SELECT 1 FROM public.compute_facility_capacity_reservations r
                      WHERE r.allocation_id=c.allocation_id AND r.signed_request_digest=p.signed_request_digest)
    );
$$;
REVOKE ALL ON FUNCTION public.compute_facility_replay_reservation_permit(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) FROM PUBLIC;

-- This is a fresh, non-actuating observation of a durable claim. Seeing the
-- exact claim in a different READ COMMITTED transaction while all validity
-- windows are still open proves it was committed before expiry. It is not
-- a recyclable token, a signed commitment, a dispatch permission, or proof
-- of a historically timely commit after expiry. A late hold remains charged.
CREATE FUNCTION public.compute_facility_check_committed_reservation_permit(
    p_permit_id TEXT, p_facility_id TEXT, p_allocation_id TEXT, p_workload_id TEXT,
    p_tenant_id TEXT, p_provider_id TEXT, p_generation BIGINT, p_create_operation_id TEXT,
    p_signed_request_digest TEXT, p_mapping_digest TEXT, p_demand_set_digest TEXT
) RETURNS boolean
LANGUAGE plpgsql SECURITY INVOKER SET search_path=pg_catalog AS $$
BEGIN
    IF current_setting('transaction_isolation')<>'read committed' THEN
        RAISE EXCEPTION 'facility permit requires read committed accounting' USING ERRCODE='55000';
    END IF;
    IF NOT public.compute_facility_replay_reservation_permit(
        p_permit_id,p_facility_id,p_allocation_id,p_workload_id,p_tenant_id,p_provider_id,
        p_generation,p_create_operation_id,p_signed_request_digest,p_mapping_digest,p_demand_set_digest) THEN
        RETURN FALSE;
    END IF;
    PERFORM public.compute_facility_validate_reservation_permit(p_allocation_id);
    RETURN TRUE;
END;
$$;
REVOKE ALL ON FUNCTION public.compute_facility_check_committed_reservation_permit(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) FROM PUBLIC;

-- An independently recorded observation is historical evidence only. The
-- claim must already be durable and the verifier must observe the exact
-- validated hold while the permit is live. The evidence transaction may
-- commit later; observed_at describes the earlier observation, not its
-- own COMMIT time. Neither a record nor its replay grants dispatch rights.
CREATE TABLE public.compute_facility_reservation_permit_observations (
    permit_id TEXT PRIMARY KEY REFERENCES public.compute_facility_reservation_permit_claims(permit_id),
    observed_at TIMESTAMPTZ NOT NULL CHECK (isfinite(observed_at)),
    observed_by NAME NOT NULL DEFAULT session_user,
    observed_xid XID8 NOT NULL DEFAULT pg_current_xact_id()
);
REVOKE ALL ON public.compute_facility_reservation_permit_observations FROM PUBLIC;
CREATE TRIGGER facility_permit_observation_immutable BEFORE UPDATE OR DELETE OR TRUNCATE
    ON public.compute_facility_reservation_permit_observations FOR EACH STATEMENT
    EXECUTE FUNCTION public.compute_facility_permit_immutable();

-- Only an independently restricted verifier may request this append.
-- An exact previous observation is not a new write or fresh authorization.
CREATE FUNCTION public.compute_facility_record_permit_observation(
    p_permit_id TEXT, p_facility_id TEXT, p_allocation_id TEXT, p_workload_id TEXT,
    p_tenant_id TEXT, p_provider_id TEXT, p_generation BIGINT, p_create_operation_id TEXT,
    p_signed_request_digest TEXT, p_mapping_digest TEXT, p_demand_set_digest TEXT
) RETURNS boolean
LANGUAGE plpgsql SECURITY INVOKER SET search_path=pg_catalog AS $$
DECLARE
    checked_at TIMESTAMPTZ;
BEGIN
    IF current_setting('transaction_isolation')<>'read committed' THEN
        RAISE EXCEPTION 'facility permit requires read committed accounting' USING ERRCODE='55000';
    END IF;
    IF NOT public.compute_facility_replay_reservation_permit(
        p_permit_id,p_facility_id,p_allocation_id,p_workload_id,p_tenant_id,p_provider_id,
        p_generation,p_create_operation_id,p_signed_request_digest,p_mapping_digest,p_demand_set_digest) THEN
        RETURN FALSE;
    END IF;
    checked_at := public.compute_facility_validate_reservation_permit(p_allocation_id);
    INSERT INTO public.compute_facility_reservation_permit_observations(permit_id,observed_at)
        VALUES(p_permit_id,checked_at) ON CONFLICT (permit_id) DO NOTHING;
    RETURN FOUND;
END;
$$;
REVOKE ALL ON FUNCTION public.compute_facility_record_permit_observation(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) FROM PUBLIC;

-- Historical evidence can be read after expiry/revocation, but a writer
-- cannot certify the durability of its own still-uncommitted observation.
CREATE FUNCTION public.compute_facility_read_permit_observation(
    p_permit_id TEXT, p_facility_id TEXT, p_allocation_id TEXT, p_workload_id TEXT,
    p_tenant_id TEXT, p_provider_id TEXT, p_generation BIGINT, p_create_operation_id TEXT,
    p_signed_request_digest TEXT, p_mapping_digest TEXT, p_demand_set_digest TEXT
) RETURNS TIMESTAMPTZ
LANGUAGE sql SECURITY INVOKER SET search_path=pg_catalog AS $$
    SELECT o.observed_at FROM public.compute_facility_reservation_permit_observations o
    WHERE o.permit_id=p_permit_id AND o.observed_xid IS DISTINCT FROM pg_current_xact_id_if_assigned()
      AND public.compute_facility_replay_reservation_permit(
          p_permit_id,p_facility_id,p_allocation_id,p_workload_id,p_tenant_id,p_provider_id,
          p_generation,p_create_operation_id,p_signed_request_digest,p_mapping_digest,p_demand_set_digest);
$$;
REVOKE ALL ON FUNCTION public.compute_facility_read_permit_observation(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) FROM PUBLIC;
