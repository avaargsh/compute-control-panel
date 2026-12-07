-- Private transactional claim primitive only. No EXECUTE grant to the
-- application writer or verifier, no SECURITY DEFINER, and no ledger write.
-- A future admission transaction must combine the claim with all authority,
-- evidence and domain capacity checks and the complete reservation INSERT.
ALTER TABLE public.compute_facility_reservation_permits
    ADD UNIQUE (permit_id, allocation_id);

CREATE TABLE public.compute_facility_reservation_permit_claims (
    permit_id TEXT PRIMARY KEY,
    allocation_id TEXT NOT NULL UNIQUE,
    claimed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp() CHECK (isfinite(claimed_at)),
    FOREIGN KEY (permit_id, allocation_id)
        REFERENCES public.compute_facility_reservation_permits(permit_id, allocation_id)
);
REVOKE ALL ON public.compute_facility_reservation_permit_claims FROM PUBLIC;
CREATE TRIGGER facility_permit_claim_immutable BEFORE UPDATE OR DELETE OR TRUNCATE
    ON public.compute_facility_reservation_permit_claims FOR EACH STATEMENT
    EXECUTE FUNCTION public.compute_facility_permit_immutable();

-- Reuse the exact authority pin at claim and deferred validation. Keeping
-- this private SECURITY INVOKER helper avoids a second authority contract.
CREATE FUNCTION public.compute_facility_lock_permit_authority(
    permit public.compute_facility_reservation_permits
) RETURNS void
LANGUAGE plpgsql SECURITY INVOKER SET search_path = pg_catalog AS $$
BEGIN
    -- Match the established global ledger lock order. A concurrent CREATE
    -- writer may use operation-first locking, so do not wait on its row.
    PERFORM 1 FROM public.compute_workloads w
    WHERE w.workload_id=permit.workload_id AND w.tenant_id=permit.tenant_id
        AND w.desired_generation=permit.desired_generation AND w.desired_state='ACTIVE'
        AND w.observed_phase='ACCEPTED' AND w.latest_allocation_id=permit.allocation_id
        AND w.project_id=permit.project_id AND w.version=permit.workload_version
        AND w.request_digest=permit.workload_request_digest
    FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'facility permit workload not current' USING ERRCODE='55000';
    END IF;
    PERFORM 1 FROM public.compute_allocations a
    WHERE a.allocation_id=permit.allocation_id AND a.workload_id=permit.workload_id
        AND a.tenant_id=permit.tenant_id AND a.provider_id=permit.provider_id
        AND a.desired_generation=permit.desired_generation AND a.phase='PENDING'
        AND a.pool_id=permit.pool_id AND a.version=permit.allocation_version
    FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'facility permit allocation not current' USING ERRCODE='55000';
    END IF;
    PERFORM 1 FROM public.compute_operations o
    WHERE o.compute_operation_id=permit.create_operation_id AND o.allocation_id=permit.allocation_id
        AND o.workload_id=permit.workload_id AND o.tenant_id=permit.tenant_id
        AND o.provider_id=permit.provider_id AND o.desired_generation=permit.desired_generation
        AND o.operation_kind='CREATE' AND o.status='PENDING' AND o.version=1 AND o.fence_token=0
        AND o.provider_request_digest=permit.create_request_digest
    FOR UPDATE NOWAIT;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'facility permit CREATE not current' USING ERRCODE='55000';
    END IF;
    -- Match the signed Go admission gate: the accepted CREATE must be
    -- the only operation for this tenant/workload/generation, including
    -- operations with a different kind, request digest or allocation.
    -- The workload FOR UPDATE lock serializes new foreign-key references;
    -- the deferred commit fence calls this same helper again.
    IF EXISTS (SELECT 1 FROM public.compute_operations o
               WHERE o.tenant_id=permit.tenant_id AND o.workload_id=permit.workload_id
                 AND o.desired_generation=permit.desired_generation
                 AND o.compute_operation_id<>permit.create_operation_id) THEN
        RAISE EXCEPTION 'facility permit competing operation' USING ERRCODE='55000';
    END IF;

    -- The accepted event is itself part of the authority pin. A plain
    -- MVCC read can see the old binding while another transaction rewrites
    -- it. Lock precisely that event after the operation; fail fast on
    -- contention rather than waiting on the outbox delivery path.
    PERFORM 1 FROM public.compute_outbox_events e
    WHERE e.producer='compute-control-panel' AND e.tenant_id=permit.tenant_id
        AND e.aggregate_type='compute_workload' AND e.aggregate_id=permit.workload_id
        AND e.aggregate_version=1 AND e.event_type='compute.workload.accepted.v1'
        AND e.payload->>'allocation_id'=permit.allocation_id AND e.payload->>'workload_id'=permit.workload_id
        AND e.payload->>'desired_generation'=permit.desired_generation::text
        AND e.payload->>'operation_id'=permit.create_operation_id
    FOR SHARE NOWAIT;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'facility permit accepted event not current' USING ERRCODE='55000';
    END IF;
END;
$$;
REVOKE ALL ON FUNCTION public.compute_facility_lock_permit_authority(
    public.compute_facility_reservation_permits) FROM PUBLIC;

-- The verifier attests the exact signature fingerprints. PostgreSQL does
-- not reverify the signatures, but it must independently pin all four
-- registered keys and their live validity windows while holding SHARE locks.
CREATE FUNCTION public.compute_facility_lock_permit_signers(
    permit public.compute_facility_reservation_permits
) RETURNS void
LANGUAGE plpgsql SECURITY INVOKER SET search_path = pg_catalog AS $$
DECLARE
    roles CONSTANT TEXT[] := ARRAY['power-budget','power-demand','cooling-budget','cooling-demand'];
    signer JSONB;
    registered public.compute_facility_signer_keys%ROWTYPE;
    earliest TIMESTAMPTZ := 'infinity';
    latest TIMESTAMPTZ := '-infinity';
    checked_at TIMESTAMPTZ;
BEGIN
    FOR i IN 1..4 LOOP
        signer := permit.signer_attributions->(i-1);
        IF jsonb_typeof(signer) IS DISTINCT FROM 'object'
           OR signer->>'role' IS DISTINCT FROM roles[i]
           OR COALESCE(signer->>'payload_sha256','') !~ '^sha256:[a-f0-9]{64}$'
           OR COALESCE(signer->>'signature_sha256','') !~ '^sha256:[a-f0-9]{64}$' THEN
            RAISE EXCEPTION 'facility permit signer attribution invalid' USING ERRCODE='55000';
        END IF;

        SELECT k.* INTO registered FROM public.compute_facility_signer_keys k
        WHERE k.facility_id=permit.facility_id AND k.role=roles[i]
            AND k.authority_id=signer->>'authority_id' AND k.key_id=signer->>'key_id'
            AND k.public_key_sha256=signer->>'public_key_sha256'
        FOR SHARE;
        IF NOT FOUND OR registered.revoked_at IS NOT NULL THEN
            RAISE EXCEPTION 'facility permit signer not current' USING ERRCODE='55000';
        END IF;
        earliest := LEAST(earliest,registered.valid_until);
        latest := GREATEST(latest,registered.valid_from);
    END LOOP;
    checked_at := clock_timestamp();
    IF checked_at<latest OR checked_at>=earliest THEN
        RAISE EXCEPTION 'facility permit signer not current' USING ERRCODE='55000';
    END IF;
END;
$$;
REVOKE ALL ON FUNCTION public.compute_facility_lock_permit_signers(
    public.compute_facility_reservation_permits) FROM PUBLIC;

CREATE FUNCTION public.compute_facility_claim_reservation_permit(
    p_permit_id TEXT, p_facility_id TEXT, p_allocation_id TEXT, p_workload_id TEXT,
    p_tenant_id TEXT, p_provider_id TEXT, p_generation BIGINT, p_create_operation_id TEXT,
    p_signed_request_digest TEXT, p_mapping_digest TEXT, p_demand_set_digest TEXT
) RETURNS void
LANGUAGE plpgsql SECURITY INVOKER SET search_path = pg_catalog AS $$
DECLARE
    permit public.compute_facility_reservation_permits%ROWTYPE;
    approval public.compute_facility_mapping_approvals%ROWTYPE;
    claimed TIMESTAMPTZ;
BEGIN
    SELECT p.* INTO permit FROM public.compute_facility_reservation_permits p
    WHERE ROW(p.permit_id,p.facility_id,p.allocation_id,p.workload_id,p.tenant_id,p.provider_id,
              p.desired_generation,p.create_operation_id,p.signed_request_digest,p.mapping_digest,p.demand_set_digest)
        = ROW(p_permit_id,p_facility_id,p_allocation_id,p_workload_id,p_tenant_id,p_provider_id,
              p_generation,p_create_operation_id,p_signed_request_digest,p_mapping_digest,p_demand_set_digest);
    IF NOT FOUND THEN
        RAISE EXCEPTION 'facility permit binding not current' USING ERRCODE='55000';
    END IF;

    PERFORM public.compute_facility_lock_permit_authority(permit);
    SELECT a.* INTO approval FROM public.compute_facility_mapping_approvals a
    WHERE a.facility_id=permit.facility_id AND a.mapping_digest=permit.mapping_digest
    FOR SHARE;
    IF NOT FOUND OR approval.revoked_at IS NOT NULL THEN
        RAISE EXCEPTION 'facility permit approval not current' USING ERRCODE='55000';
    END IF;
    PERFORM public.compute_facility_lock_permit_signers(permit);
    IF EXISTS (SELECT 1 FROM public.compute_facility_capacity_reservations r
               WHERE r.allocation_id=permit.allocation_id) THEN
        RAISE EXCEPTION 'facility permit allocation already reserved' USING ERRCODE='55000';
    END IF;

    -- Use the database clock after acquiring authority locks. The allocation
    -- lock serializes competing claims even with different permit IDs.
    claimed := clock_timestamp();
    IF claimed < permit.issued_at OR claimed >= permit.valid_until
       OR claimed < approval.approved_at OR claimed >= approval.valid_until THEN
        RAISE EXCEPTION 'facility permit expired or not yet valid' USING ERRCODE='55000';
    END IF;
    INSERT INTO public.compute_facility_reservation_permit_claims(permit_id,allocation_id,claimed_at)
    VALUES(permit.permit_id,permit.allocation_id,claimed);
    -- A caller holding locks for longer must not turn the earlier time into
    -- an authorization. Future admission still needs a final pre-commit check.
    IF clock_timestamp() >= LEAST(permit.valid_until,approval.valid_until) THEN
        RAISE EXCEPTION 'facility permit expired during claim' USING ERRCODE='55000';
    END IF;
END;
$$;
REVOKE ALL ON FUNCTION public.compute_facility_claim_reservation_permit(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) FROM PUBLIC;
