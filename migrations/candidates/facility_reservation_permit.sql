-- Candidate lockdown only. The writer must lose its raw INSERT capability
-- before a replacement admission entry point is exposed. Neither this DDL
-- nor an attestation authorizes a capacity hold. Permit issuance by an
-- independently verified service and atomic consumption are future work.
REVOKE INSERT ON public.compute_facility_capacity_reservations FROM ccp_facility_writer_candidate;
REVOKE INSERT (allocation_id,workload_id,tenant_id,provider_id,desired_generation,create_operation_id,
    domain_id,kind,domain_revision,watts,evidence_digest,evidence_valid_until,
    qualification_evidence_type,qualification_revision,qualification_evidence_digest,qualification_valid_until,qualification_watts,
    topology_revision,topology_evidence_digest,topology_valid_until,topology_manifest_digest,
    telemetry_mode,telemetry_source_id,telemetry_key_digest,signed_request_digest,signed_approval_receipt,reserved_at)
    ON public.compute_facility_capacity_reservations FROM ccp_facility_writer_candidate;

CREATE ROLE ccp_facility_verifier_candidate
    NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
GRANT USAGE ON SCHEMA public TO ccp_facility_verifier_candidate;

CREATE TABLE public.compute_facility_reservation_permits (
    permit_id TEXT PRIMARY KEY CHECK (permit_id ~ '^sha256:[a-f0-9]{64}$'),
    facility_id TEXT NOT NULL REFERENCES public.compute_facility_mapping_approvals(facility_id),
    allocation_id TEXT NOT NULL,
    workload_id TEXT NOT NULL,
    tenant_id TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    desired_generation BIGINT NOT NULL CHECK (desired_generation>0),
    create_operation_id TEXT NOT NULL,
    signed_request_digest TEXT NOT NULL CHECK (signed_request_digest ~ '^sha256:[a-f0-9]{64}$'),
    mapping_digest TEXT NOT NULL CHECK (mapping_digest ~ '^sha256:[a-f0-9]{64}$'),
    demand_set_digest TEXT NOT NULL CHECK (demand_set_digest ~ '^sha256:[a-f0-9]{64}$'),
    -- Immutable attribution from independently verified signature envelopes.
    signer_attributions JSONB NOT NULL CHECK (CASE WHEN jsonb_typeof(signer_attributions)='array'
        THEN jsonb_array_length(signer_attributions)=4 ELSE FALSE END),
    -- Persist the versioned authority pin attested by the verifier. A
    -- digest alone cannot be checked against mutable authority rows.
    project_id TEXT NOT NULL CHECK (length(project_id) BETWEEN 1 AND 256 AND btrim(project_id)=project_id),
    pool_id TEXT NOT NULL CHECK (length(pool_id) BETWEEN 1 AND 256 AND btrim(pool_id)=pool_id),
    workload_version BIGINT NOT NULL CHECK (workload_version>0),
    allocation_version BIGINT NOT NULL CHECK (allocation_version>0),
    workload_request_digest TEXT NOT NULL CHECK (workload_request_digest ~ '^sha256:[a-f0-9]{64}$'),
    create_request_digest TEXT NOT NULL CHECK (create_request_digest ~ '^sha256:[a-f0-9]{64}$'),
    issued_by NAME NOT NULL DEFAULT session_user,
    issued_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    valid_until TIMESTAMPTZ NOT NULL,
    CHECK (isfinite(issued_at) AND isfinite(valid_until)
        AND valid_until>issued_at AND valid_until<=issued_at+interval '5 minutes'),
    FOREIGN KEY (allocation_id, workload_id, tenant_id, provider_id, desired_generation)
        REFERENCES public.compute_allocations (allocation_id, workload_id, tenant_id, provider_id, desired_generation),
    FOREIGN KEY (create_operation_id, workload_id, tenant_id, provider_id, desired_generation)
        REFERENCES public.compute_operations (compute_operation_id, workload_id, tenant_id, provider_id, desired_generation)
);
REVOKE ALL ON public.compute_facility_reservation_permits FROM PUBLIC;
GRANT INSERT (permit_id,facility_id,allocation_id,workload_id,tenant_id,provider_id,
    desired_generation,create_operation_id,signed_request_digest,mapping_digest,demand_set_digest,valid_until,
    project_id,pool_id,workload_version,allocation_version,workload_request_digest,create_request_digest,signer_attributions)
    ON public.compute_facility_reservation_permits TO ccp_facility_verifier_candidate;

CREATE FUNCTION public.compute_facility_permit_immutable() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    RAISE EXCEPTION 'facility verifier attestation is immutable' USING ERRCODE='23514';
END;
$$;
REVOKE ALL ON FUNCTION public.compute_facility_permit_immutable() FROM PUBLIC;
CREATE TRIGGER facility_permit_immutable BEFORE UPDATE OR DELETE OR TRUNCATE
    ON public.compute_facility_reservation_permits FOR EACH STATEMENT
    EXECUTE FUNCTION public.compute_facility_permit_immutable();
