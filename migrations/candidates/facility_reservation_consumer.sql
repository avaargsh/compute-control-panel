-- Candidate only: execute in one administrative transaction on the isolated
-- rehearsal schema. The verifier remains trusted to issue signed plans.
-- The trusted verifier validates Ed25519 before issuance. The consumer
-- rechecks the exact pinned signed sample, active source and projection.
-- FIXTURE remains available only in the isolated candidate schema. No
-- physical telemetry acquisition or production admission is enabled.
CREATE ROLE ccp_facility_consumer_owner_candidate
    NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
GRANT USAGE ON SCHEMA public TO ccp_facility_consumer_owner_candidate;
GRANT SELECT ON public.compute_workloads,public.compute_allocations,public.compute_operations,
    public.compute_outbox_events,public.compute_facility_mapping_approvals,
    public.compute_facility_placement_envelopes,public.compute_facility_signer_keys,
    public.compute_facility_capacity_domains,public.compute_facility_capacity_accounting,
    public.compute_facility_capacity_reservations,public.compute_facility_reservation_permits,
    public.compute_facility_reservation_permit_claims,
    public.compute_host_identity_bindings,public.compute_providers,
    public.compute_facility_telemetry_sources,public.compute_facility_telemetry_samples
    TO ccp_facility_consumer_owner_candidate;
GRANT UPDATE (workload_id) ON public.compute_workloads TO ccp_facility_consumer_owner_candidate;
GRANT UPDATE (allocation_id) ON public.compute_allocations TO ccp_facility_consumer_owner_candidate;
GRANT UPDATE (compute_operation_id) ON public.compute_operations TO ccp_facility_consumer_owner_candidate;
GRANT UPDATE (facility_id) ON public.compute_facility_mapping_approvals TO ccp_facility_consumer_owner_candidate;
GRANT UPDATE (allocation_id) ON public.compute_facility_placement_envelopes TO ccp_facility_consumer_owner_candidate;
GRANT UPDATE (facility_id) ON public.compute_facility_signer_keys TO ccp_facility_consumer_owner_candidate;
GRANT UPDATE (domain_id) ON public.compute_facility_capacity_domains TO ccp_facility_consumer_owner_candidate;
GRANT UPDATE (domain_id) ON public.compute_facility_telemetry_sources TO ccp_facility_consumer_owner_candidate;
GRANT UPDATE (domain_id) ON public.compute_facility_telemetry_samples TO ccp_facility_consumer_owner_candidate;
GRANT INSERT (permit_id,allocation_id,claimed_at) ON public.compute_facility_reservation_permit_claims
    TO ccp_facility_consumer_owner_candidate;
GRANT INSERT (allocation_id,workload_id,tenant_id,provider_id,desired_generation,create_operation_id,
    domain_id,kind,domain_revision,watts,evidence_digest,evidence_valid_until,
    qualification_evidence_type,qualification_revision,qualification_evidence_digest,qualification_valid_until,qualification_watts,
    topology_revision,topology_evidence_digest,topology_valid_until,topology_manifest_digest,
    telemetry_mode,telemetry_source_id,telemetry_key_digest,signed_request_digest,signed_approval_receipt,reserved_at)
    ON public.compute_facility_capacity_reservations TO ccp_facility_consumer_owner_candidate;
GRANT EXECUTE ON FUNCTION public.compute_facility_claim_reservation_permit(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) TO ccp_facility_consumer_owner_candidate;
GRANT EXECUTE ON FUNCTION public.compute_facility_lock_permit_authority(
    public.compute_facility_reservation_permits) TO ccp_facility_consumer_owner_candidate;

-- Row locks are not mutation authority, including for the function owner.
CREATE FUNCTION public.compute_facility_consumer_lock_only() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
    IF current_user='ccp_facility_consumer_owner_candidate' THEN
        RAISE EXCEPTION 'facility consumer identity is lock only' USING ERRCODE='42501';
    END IF;
    RETURN NULL;
END;
$$;
REVOKE ALL ON FUNCTION public.compute_facility_consumer_lock_only() FROM PUBLIC;
DO $$
DECLARE rel TEXT;
BEGIN
    FOREACH rel IN ARRAY ARRAY['compute_workloads','compute_allocations','compute_operations',
        'compute_facility_mapping_approvals','compute_facility_placement_envelopes',
        'compute_facility_signer_keys','compute_facility_capacity_domains',
        'compute_facility_telemetry_sources','compute_facility_telemetry_samples'] LOOP
        EXECUTE format('CREATE TRIGGER facility_consumer_lock_only BEFORE UPDATE ON public.%I FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_consumer_lock_only()', rel);
    END LOOP;
END;
$$;

-- Deferred triggers execute after the consumer function returns. They must
-- independently retain only the private owner permissions, never be granted
-- raw table access through the runtime user. No caller can invoke either
-- trigger function directly.
ALTER FUNCTION public.compute_facility_permit_commit_fence() OWNER TO ccp_facility_consumer_owner_candidate;
ALTER FUNCTION public.compute_facility_permit_commit_fence() SECURITY DEFINER;
ALTER FUNCTION public.compute_facility_permit_plan_fence() OWNER TO ccp_facility_consumer_owner_candidate;
ALTER FUNCTION public.compute_facility_permit_plan_fence() SECURITY DEFINER;

CREATE FUNCTION public.compute_facility_consume_reservation_permit(
    p_permit_id TEXT,p_allocation_id TEXT,p_tenant_id TEXT,p_request_digest TEXT,p_demand_digest TEXT
) RETURNS BOOLEAN
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE
    p public.compute_facility_reservation_permits%ROWTYPE;
    w public.compute_workloads%ROWTYPE;
    a public.compute_allocations%ROWTYPE;
    o public.compute_operations%ROWTYPE;
    e public.compute_facility_placement_envelopes%ROWTYPE;
    k public.compute_facility_signer_keys%ROWTYPE;
    source public.compute_facility_telemetry_sources%ROWTYPE;
    sample public.compute_facility_telemetry_samples%ROWTYPE;
    c TEXT;
    binding JSONB;
    scope JSONB;
    signer RECORD;
    d RECORD;
    n BIGINT;
    held NUMERIC;
    committed NUMERIC;
BEGIN
    IF NOT pg_has_role(session_user,'ccp_facility_writer_candidate','USAGE')
       OR pg_has_role(session_user,'ccp_facility_verifier_candidate','MEMBER')
       OR EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname=session_user
           AND (rolsuper OR rolcreaterole OR rolcreatedb OR rolreplication OR rolbypassrls)) THEN
        RAISE EXCEPTION 'facility consumer requires restricted runtime login' USING ERRCODE='42501';
    END IF;
    IF current_setting('transaction_isolation')<>'read committed' THEN
        RAISE EXCEPTION 'facility consumer requires read committed' USING ERRCODE='55000';
    END IF;
    SELECT * INTO p FROM public.compute_facility_reservation_permits
    WHERE permit_id=p_permit_id AND allocation_id=p_allocation_id AND tenant_id=p_tenant_id
        AND signed_request_digest=p_request_digest AND demand_set_digest=p_demand_digest;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'facility consumer permit binding not current' USING ERRCODE='55000';
    END IF;
    SELECT * INTO STRICT w FROM public.compute_workloads
        WHERE workload_id=p.workload_id AND tenant_id=p.tenant_id FOR UPDATE;
    SELECT * INTO STRICT a FROM public.compute_allocations
        WHERE allocation_id=p.allocation_id AND tenant_id=p.tenant_id FOR UPDATE;
    SELECT permit_id INTO c FROM public.compute_facility_reservation_permit_claims WHERE allocation_id=p.allocation_id;
    IF FOUND THEN
        IF c=p.permit_id AND EXISTS(SELECT 1 FROM public.compute_facility_capacity_reservations
            WHERE allocation_id=p.allocation_id) THEN
            RETURN FALSE;
        END IF;
        RAISE EXCEPTION 'facility consumer historical permit conflict' USING ERRCODE='55000';
    END IF;

    -- Locks Workload -> Allocation -> CREATE NOWAIT -> mapping approval.
    PERFORM public.compute_facility_claim_reservation_permit(p.permit_id,p.facility_id,p.allocation_id,
        p.workload_id,p.tenant_id,p.provider_id,p.desired_generation,p.create_operation_id,
        p.signed_request_digest,p.mapping_digest,p.demand_set_digest);
    SELECT * INTO STRICT o FROM public.compute_operations WHERE compute_operation_id=p.create_operation_id;
    binding := p.receipt_plan->'binding';
    scope := binding->'Scope';
    IF ROW(w.project_id,w.owner_service,w.owner_resource_type,w.owner_resource_id,w.request_digest,w.version,
           a.pool_id,a.version,o.provider_request_digest,o.version)
       IS DISTINCT FROM ROW(scope->>'ProjectID',p.receipt_plan->>'owner_service',p.receipt_plan->>'resource_type',
           p.receipt_plan->>'resource_id',binding->>'WorkloadRequestDigest',(binding->>'WorkloadVersion')::bigint,
           scope->>'PoolID',(binding->>'AllocationVersion')::bigint,binding->>'CreateRequestDigest',(binding->>'CreateVersion')::bigint)
       OR ROW(scope->>'TenantID',scope->>'WorkloadID',scope->>'AllocationID',scope->>'ProviderID',
              (binding->>'Generation')::bigint,binding->>'CreateOperationID')
          IS DISTINCT FROM ROW(p.tenant_id,p.workload_id,p.allocation_id,p.provider_id,p.desired_generation,p.create_operation_id)
       OR (SELECT count(*) FROM public.compute_operations
          WHERE tenant_id=p.tenant_id AND workload_id=p.workload_id AND desired_generation=p.desired_generation)<>1 THEN
        RAISE EXCEPTION 'facility consumer accepted binding changed' USING ERRCODE='55000';
    END IF;
    SELECT * INTO STRICT e FROM public.compute_facility_placement_envelopes
        WHERE allocation_id=p.allocation_id FOR UPDATE;
    IF ROW(e.workload_id,e.tenant_id,e.provider_id,e.pool_id,e.desired_generation,e.create_operation_id,e.request_digest,e.state)
       IS DISTINCT FROM ROW(p.workload_id,p.tenant_id,p.provider_id,a.pool_id,p.desired_generation,p.create_operation_id,w.request_digest,'ACTIVE'::text)
       OR jsonb_build_object('power_watts',e.power_watts,'cooling_watts',e.cooling_watts,'hosts',e.hosts)
          IS DISTINCT FROM p.receipt_plan->'placement'
       OR clock_timestamp()>=e.valid_until
       OR EXISTS (SELECT 1 FROM jsonb_array_elements(e.hosts) h WHERE NOT EXISTS (
           SELECT 1 FROM public.compute_host_identity_bindings b JOIN public.compute_providers v
           ON v.provider_id=b.provider_id AND v.cluster_scope=b.cluster_scope
           WHERE b.provider_id=p.provider_id AND b.host_id=h->>'host_id')) THEN
        RAISE EXCEPTION 'facility consumer placement changed' USING ERRCODE='55000';
    END IF;

    -- Only a current independent signer registration can authorize a new
    -- hold. The verifier checked cryptographic signatures on issuance.
    SELECT count(DISTINCT x.role) INTO n FROM jsonb_to_recordset(p.receipt_plan->'approval'->'signers') AS x(role TEXT);
    IF n<>4 OR jsonb_array_length(p.receipt_plan->'approval'->'signers')<>4 THEN
        RAISE EXCEPTION 'facility consumer signer roster invalid' USING ERRCODE='55000';
    END IF;
    FOR signer IN SELECT * FROM jsonb_to_recordset(p.receipt_plan->'approval'->'signers')
        AS x(role TEXT,authority_id TEXT,key_id TEXT,public_key_sha256 TEXT) ORDER BY role COLLATE "C"
    LOOP
        SELECT * INTO k FROM public.compute_facility_signer_keys
        WHERE facility_id=p.facility_id AND role=signer.role AND authority_id=signer.authority_id
            AND key_id=signer.key_id FOR SHARE;
        IF NOT FOUND OR k.public_key_sha256 IS DISTINCT FROM signer.public_key_sha256 OR k.revoked_at IS NOT NULL
           OR clock_timestamp()<k.valid_from OR clock_timestamp()>=k.valid_until THEN
            RAISE EXCEPTION 'facility consumer signer not current' USING ERRCODE='55000';
        END IF;
    END LOOP;

    -- Lock all physical domains in canonical order before inserting. The
    -- final deferred fence repeats capacity/receipt checks at commit.
    n := 0;
    FOR d IN SELECT b.*,x.watts AS requested_watts,x.domain_revision AS plan_revision,
        x.evidence_digest AS plan_evidence,x.evidence_valid_until AS plan_until,
        x.qualification_revision AS plan_qualification,x.qualification_evidence_digest AS plan_qualification_digest,
        x.qualification_valid_until AS plan_qualification_until,x.qualification_watts AS plan_qualification_watts,
        x.topology_revision AS plan_topology_revision,x.topology_evidence_digest AS plan_topology_evidence,
        x.topology_valid_until AS plan_topology_until,x.telemetry_mode AS plan_mode,
        x.telemetry_source_id AS plan_source,x.telemetry_key_digest AS plan_key,
        x.telemetry_observed_at AS plan_observed_at,x.telemetry_signature_digest AS plan_signature,
        x.rated_watts AS plan_rated,x.operational_watts AS plan_operational,
        x.safety_margin_watts AS plan_margin,x.unmanaged_watts AS plan_unmanaged,x.actual_managed_watts AS plan_actual
        FROM jsonb_to_recordset(p.receipt_plan->'domains') AS x(
            domain_id TEXT,kind TEXT,watts BIGINT,domain_revision BIGINT,evidence_digest TEXT,evidence_valid_until TIMESTAMPTZ,
            qualification_revision BIGINT,qualification_evidence_digest TEXT,qualification_valid_until TIMESTAMPTZ,qualification_watts BIGINT,
            topology_revision BIGINT,topology_evidence_digest TEXT,topology_valid_until TIMESTAMPTZ,
            telemetry_mode TEXT,telemetry_source_id TEXT,telemetry_key_digest TEXT,
            telemetry_observed_at TIMESTAMPTZ,telemetry_signature_digest TEXT,
            rated_watts BIGINT,operational_watts BIGINT,safety_margin_watts BIGINT,unmanaged_watts BIGINT,actual_managed_watts BIGINT)
        JOIN public.compute_facility_capacity_domains b USING(domain_id,kind)
        ORDER BY b.domain_id COLLATE "C",b.kind COLLATE "C" FOR NO KEY UPDATE OF b
    LOOP
        n := n+1;
        IF d.plan_mode IS DISTINCT FROM d.telemetry_mode
           OR d.qualification_state<>'QUALIFIED' OR d.qualification_evidence_type IS DISTINCT FROM 'REAL'
           OR ROW(d.revision,d.evidence_digest,d.valid_until,d.qualification_revision,d.qualification_evidence_digest,
                  d.qualification_valid_until,d.qualified_watts,e.topology_revision,e.evidence_digest,e.valid_until)
               IS DISTINCT FROM ROW(d.plan_revision,d.plan_evidence,d.plan_until,d.plan_qualification,d.plan_qualification_digest,
                  d.plan_qualification_until,d.plan_qualification_watts,d.plan_topology_revision,d.plan_topology_evidence,d.plan_topology_until)
           OR clock_timestamp()>=LEAST(d.valid_until,d.qualification_valid_until) THEN
            RAISE EXCEPTION 'facility consumer domain not current or unsupported telemetry' USING ERRCODE='55000';
        END IF;
        -- Pin the physical projection separately from aggregate holds. A
        -- favorable same-revision rewrite must not reuse a valid signature.
        IF ROW(d.rated_watts,d.operational_watts,d.safety_margin_watts,d.unmanaged_watts,d.actual_managed_watts)
           IS DISTINCT FROM ROW(d.plan_rated,d.plan_operational,d.plan_margin,d.plan_unmanaged,d.plan_actual) THEN
            RAISE EXCEPTION 'facility consumer telemetry projection changed' USING ERRCODE='55000';
        END IF;
        IF d.telemetry_mode='SIGNED' THEN
            -- Domain -> active source -> exact sample. These share locks
            -- serialize revocation and sample replacement until commit.
            SELECT * INTO source FROM public.compute_facility_telemetry_sources
                WHERE domain_id=d.domain_id AND kind=d.kind AND source_id=d.plan_source
                AND state='ACTIVE' FOR SHARE;
            IF NOT FOUND OR source.revoked_at IS NOT NULL
               OR ('sha256:' || encode(sha256(source.public_key),'hex')) IS DISTINCT FROM d.plan_key THEN
                RAISE EXCEPTION 'facility consumer telemetry source not current' USING ERRCODE='55000';
            END IF;
            SELECT * INTO sample FROM public.compute_facility_telemetry_samples
                WHERE domain_id=d.domain_id AND kind=d.kind AND revision=d.revision FOR SHARE;
            IF NOT FOUND OR ROW(sample.source_id,sample.evidence_digest,sample.valid_until,sample.observed_at)
                IS DISTINCT FROM ROW(d.plan_source,d.plan_evidence,d.plan_until,d.plan_observed_at)
               OR sample.observed_at<source.enrolled_at OR sample.observed_at>clock_timestamp()
               OR clock_timestamp()>=sample.valid_until
               OR ('sha256:' || encode(sha256(sample.payload),'hex')) IS DISTINCT FROM d.plan_evidence
               OR ('sha256:' || encode(sha256(sample.signature),'hex')) IS DISTINCT FROM d.plan_signature THEN
                RAISE EXCEPTION 'facility consumer telemetry sample not current' USING ERRCODE='55000';
            END IF;
        ELSIF d.telemetry_mode<>'FIXTURE' OR d.plan_source IS DISTINCT FROM ''::text
           OR d.plan_key IS DISTINCT FROM ''::text OR d.plan_signature IS DISTINCT FROM ''::text
           OR d.plan_observed_at IS NOT NULL THEN
            RAISE EXCEPTION 'facility consumer unsupported telemetry plan' USING ERRCODE='55000';
        END IF;
        SELECT COALESCE(sum(watts) FILTER(WHERE accounting_state<>'RELEASED'),0),
            COALESCE(sum(watts) FILTER(WHERE accounting_state='COMMITTED'),0)
            INTO held,committed FROM public.compute_facility_capacity_accounting WHERE domain_id=d.domain_id AND kind=d.kind;
        IF d.rated_watts<=0 OR d.qualified_watts>d.rated_watts OR d.operational_watts>d.qualified_watts
           OR d.unmanaged_watts IS NULL OR d.actual_managed_watts IS NULL OR d.actual_managed_watts>committed
           OR d.requested_watts IS NULL OR d.requested_watts<=0
           OR held+d.unmanaged_watts+d.safety_margin_watts+d.requested_watts>d.operational_watts THEN
            RAISE EXCEPTION 'facility consumer capacity unavailable' USING ERRCODE='55000';
        END IF;
    END LOOP;
    IF n<>jsonb_array_length(p.receipt_plan->'domains') OR n NOT BETWEEN 1 AND 64 THEN
        RAISE EXCEPTION 'facility consumer domain set missing' USING ERRCODE='55000';
    END IF;

    INSERT INTO public.compute_facility_capacity_reservations
        (allocation_id,workload_id,tenant_id,provider_id,desired_generation,create_operation_id,
        domain_id,kind,domain_revision,watts,evidence_digest,evidence_valid_until,
        qualification_evidence_type,qualification_revision,qualification_evidence_digest,qualification_valid_until,qualification_watts,
        topology_revision,topology_evidence_digest,topology_valid_until,topology_manifest_digest,
        telemetry_mode,telemetry_source_id,telemetry_key_digest,signed_request_digest,signed_approval_receipt,reserved_at)
    SELECT p.allocation_id,p.workload_id,p.tenant_id,p.provider_id,p.desired_generation,p.create_operation_id,
        x.domain_id,x.kind,x.domain_revision,x.watts,x.evidence_digest,x.evidence_valid_until,
        x.qualification_evidence_type,x.qualification_revision,x.qualification_evidence_digest,x.qualification_valid_until,x.qualification_watts,
        x.topology_revision,x.topology_evidence_digest,x.topology_valid_until,x.topology_manifest_digest,
        x.telemetry_mode,x.telemetry_source_id,x.telemetry_key_digest,p.signed_request_digest,p.receipt_plan->'approval',clock_timestamp()
    FROM jsonb_populate_recordset(NULL::public.compute_facility_capacity_reservations,p.receipt_plan->'domains') x
    ORDER BY x.domain_id COLLATE "C",x.kind COLLATE "C";
    IF clock_timestamp()>=p.valid_until THEN
        RAISE EXCEPTION 'facility consumer permit expired' USING ERRCODE='55000';
    END IF;
    RETURN TRUE;
END;
$$;
REVOKE ALL ON FUNCTION public.compute_facility_consume_reservation_permit(TEXT,TEXT,TEXT,TEXT,TEXT) FROM PUBLIC;
ALTER FUNCTION public.compute_facility_consume_reservation_permit(TEXT,TEXT,TEXT,TEXT,TEXT)
    OWNER TO ccp_facility_consumer_owner_candidate;
GRANT EXECUTE ON FUNCTION public.compute_facility_consume_reservation_permit(TEXT,TEXT,TEXT,TEXT,TEXT)
    TO ccp_facility_writer_candidate;
