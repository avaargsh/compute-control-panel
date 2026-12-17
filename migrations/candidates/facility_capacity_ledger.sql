-- CANDIDATE ONLY: isolated PostgreSQL reservation rehearsal. Not installed by
-- the numbered migration runner, not a qualification/evidence authority.
-- Physical capacity is global, NOT partitioned by tenant, Pool or Provider.
CREATE TABLE public.compute_facility_capacity_domains (
    domain_id TEXT NOT NULL CHECK (length(domain_id) BETWEEN 1 AND 256 AND btrim(domain_id)=domain_id),
    kind TEXT NOT NULL CHECK (kind IN ('POWER','COOLING')),
    revision BIGINT NOT NULL CHECK (revision > 0),
    rated_watts BIGINT NOT NULL CHECK (rated_watts > 0),
    qualified_watts BIGINT NOT NULL CHECK (qualified_watts BETWEEN 0 AND rated_watts),
    operational_watts BIGINT NOT NULL CHECK (operational_watts BETWEEN 0 AND qualified_watts),
    safety_margin_watts BIGINT NOT NULL CHECK (safety_margin_watts >= 0),
    unmanaged_watts BIGINT CHECK (unmanaged_watts >= 0),
    actual_managed_watts BIGINT CHECK (actual_managed_watts >= 0),
    evidence_digest TEXT NOT NULL CHECK (evidence_digest ~ '^sha256:[a-f0-9]{64}$'),
    valid_until TIMESTAMPTZ NOT NULL CHECK (isfinite(valid_until)),
    -- Explicit candidate trust mode. FIXTURE is only for disposable tests.
    telemetry_mode TEXT NOT NULL CHECK (telemetry_mode IN ('FIXTURE','SIGNED')),
    -- Independent site qualification; telemetry cannot substitute for a
    -- qualification receipt. Only administrative fixture inputs exist here.
    qualification_state TEXT NOT NULL DEFAULT 'UNQUALIFIED'
        CHECK (qualification_state IN ('UNQUALIFIED','QUALIFIED','REVOKED')),
    qualification_evidence_type TEXT CHECK (qualification_evidence_type IN ('REAL','LAB','SIMULATED')),
    qualification_revision BIGINT CHECK (qualification_revision > 0),
    qualification_evidence_digest TEXT CHECK (qualification_evidence_digest ~ '^sha256:[a-f0-9]{64}$'),
    qualification_valid_until TIMESTAMPTZ CHECK (isfinite(qualification_valid_until)),
    PRIMARY KEY (domain_id, kind),
    CHECK (num_nonnulls(qualification_evidence_type,qualification_revision,qualification_evidence_digest,qualification_valid_until) IN (0,4)),
    CHECK (qualification_state<>'QUALIFIED' OR qualification_revision IS NOT NULL)
);

-- Source IDs identify key incarnations within a physical domain. Rotation is
-- revoke-then-enroll, never replacement or resurrection. At most one source
-- is active per domain; the ledger never resets its domain revision.
CREATE TABLE public.compute_facility_telemetry_sources (
    domain_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    source_id TEXT NOT NULL CHECK (length(source_id) BETWEEN 1 AND 256 AND btrim(source_id)=source_id),
    public_key BYTEA NOT NULL CHECK (octet_length(public_key)=32),
    state TEXT NOT NULL DEFAULT 'ACTIVE' CHECK (state IN ('ACTIVE','REVOKED')),
    enrolled_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp() CHECK (isfinite(enrolled_at)),
    revoked_at TIMESTAMPTZ CHECK (isfinite(revoked_at) AND revoked_at>=enrolled_at),
    PRIMARY KEY (domain_id,kind,source_id),
    UNIQUE (domain_id,kind,public_key),
    FOREIGN KEY (domain_id,kind) REFERENCES public.compute_facility_capacity_domains(domain_id,kind),
    CHECK ((state='ACTIVE' AND revoked_at IS NULL) OR (state='REVOKED' AND revoked_at IS NOT NULL))
);
CREATE UNIQUE INDEX compute_facility_telemetry_one_active_source
    ON public.compute_facility_telemetry_sources(domain_id,kind) WHERE state='ACTIVE';

CREATE FUNCTION public.compute_facility_telemetry_mode_guard() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF OLD.telemetry_mode='SIGNED' AND NEW.telemetry_mode<>'SIGNED' THEN
        RAISE EXCEPTION 'signed facility domain cannot revert to fixture'
            USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER compute_facility_telemetry_mode_guard
    BEFORE UPDATE OF telemetry_mode ON public.compute_facility_capacity_domains
    FOR EACH ROW EXECUTE FUNCTION public.compute_facility_telemetry_mode_guard();

CREATE FUNCTION public.compute_facility_telemetry_source_guard() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE
    mode TEXT;
BEGIN
    IF TG_OP='INSERT' THEN
        -- Registration serializes with the domain and requires one-way
        -- signed mode. Database time, not a caller's timestamp, starts trust.
        SELECT telemetry_mode INTO mode FROM public.compute_facility_capacity_domains
            WHERE domain_id=NEW.domain_id AND kind=NEW.kind FOR UPDATE;
        IF mode IS DISTINCT FROM 'SIGNED' OR NEW.state<>'ACTIVE' OR NEW.revoked_at IS NOT NULL THEN
            RAISE EXCEPTION 'facility telemetry source must enroll in a signed domain'
                USING ERRCODE = '55000';
        END IF;
        NEW.enrolled_at := clock_timestamp();
        RETURN NEW;
    END IF;
    IF TG_OP<>'UPDATE' THEN
        RAISE EXCEPTION 'facility telemetry source history cannot be deleted'
            USING ERRCODE = '55000';
    END IF;
    IF (to_jsonb(NEW)-'state') IS DISTINCT FROM (to_jsonb(OLD)-'state')
       OR (OLD.state='REVOKED' AND NEW.state<>'REVOKED') THEN
        RAISE EXCEPTION 'facility telemetry source identity or revocation cannot be rewritten'
            USING ERRCODE = '55000';
    END IF;
    IF OLD.state='ACTIVE' AND NEW.state='REVOKED' THEN
        NEW.revoked_at := clock_timestamp();
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER compute_facility_telemetry_source_row_guard
    BEFORE INSERT OR UPDATE OR DELETE ON public.compute_facility_telemetry_sources
    FOR EACH ROW EXECUTE FUNCTION public.compute_facility_telemetry_source_guard();
CREATE TRIGGER compute_facility_telemetry_source_truncate_guard
    BEFORE TRUNCATE ON public.compute_facility_telemetry_sources
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_telemetry_source_guard();

-- Immutable-by-contract signed observations; projected domain updates and
-- sample inserts commit together. No runtime grants or production issuer.
CREATE TABLE public.compute_facility_telemetry_samples (
    domain_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    revision BIGINT NOT NULL CHECK (revision>0),
    source_id TEXT NOT NULL,
    observed_at TIMESTAMPTZ NOT NULL CHECK (isfinite(observed_at)),
    valid_until TIMESTAMPTZ NOT NULL CHECK (isfinite(valid_until)),
    evidence_digest TEXT NOT NULL CHECK (evidence_digest ~ '^sha256:[a-f0-9]{64}$'),
    payload BYTEA NOT NULL CHECK (octet_length(payload) BETWEEN 1 AND 8192),
    signature BYTEA NOT NULL CHECK (octet_length(signature)=64),
    PRIMARY KEY (domain_id,kind,revision),
    FOREIGN KEY (domain_id,kind,source_id) REFERENCES public.compute_facility_telemetry_sources(domain_id,kind,source_id),
    CHECK (observed_at<valid_until AND valid_until-observed_at<=interval '2 minutes')
);

-- Administrative pre-placement envelope, scoped to exact accepted request.
-- Neither this table nor its fixture issues a physical host binding.
CREATE TABLE public.compute_facility_placement_envelopes (
    allocation_id TEXT PRIMARY KEY,
    workload_id TEXT NOT NULL,
    tenant_id TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    pool_id TEXT NOT NULL,
    desired_generation BIGINT NOT NULL CHECK (desired_generation > 0),
    create_operation_id TEXT NOT NULL,
    request_digest TEXT NOT NULL CHECK (request_digest ~ '^sha256:[a-f0-9]{64}$'),
    topology_revision BIGINT NOT NULL CHECK (topology_revision > 0),
    evidence_digest TEXT NOT NULL CHECK (evidence_digest ~ '^sha256:[a-f0-9]{64}$'),
    valid_until TIMESTAMPTZ NOT NULL CHECK (isfinite(valid_until)),
    state TEXT NOT NULL CHECK (state IN ('ACTIVE','REVOKED')),
    power_watts BIGINT NOT NULL CHECK (power_watts > 0),
    cooling_watts BIGINT NOT NULL CHECK (cooling_watts > 0),
    hosts JSONB NOT NULL CHECK (CASE WHEN jsonb_typeof(hosts)='array'
        THEN jsonb_array_length(hosts) BETWEEN 1 AND 64 ELSE FALSE END),
    FOREIGN KEY (allocation_id, workload_id, tenant_id, provider_id, desired_generation)
        REFERENCES public.compute_allocations (allocation_id, workload_id, tenant_id, provider_id, desired_generation),
    FOREIGN KEY (create_operation_id, workload_id, tenant_id, provider_id, desired_generation)
        REFERENCES public.compute_operations (compute_operation_id, workload_id, tenant_id, provider_id, desired_generation)
);

-- Administrative source registry for signed Kueue snapshots. An asserted
-- source label or a TLS connection alone cannot authorize this assessment.
-- No application login, issuer, production key or Kubernetes mutation path
-- is provisioned by this rehearsal.
CREATE TABLE public.compute_facility_admission_sources (
    tenant_id TEXT NOT NULL,
    provider_id TEXT NOT NULL REFERENCES public.compute_providers(provider_id),
    cluster_scope TEXT NOT NULL,
    namespace TEXT NOT NULL,
    source_id TEXT NOT NULL,
    key_id TEXT NOT NULL,
    check_name TEXT NOT NULL,
    cluster_queue TEXT NOT NULL,
    public_key BYTEA NOT NULL CHECK (octet_length(public_key)=32),
    valid_from TIMESTAMPTZ NOT NULL CHECK (isfinite(valid_from)),
    valid_until TIMESTAMPTZ NOT NULL CHECK (isfinite(valid_until) AND valid_until > valid_from),
    maximum_age_seconds INTEGER NOT NULL CHECK (maximum_age_seconds BETWEEN 1 AND 60),
    state TEXT NOT NULL CHECK (state IN ('ACTIVE','REVOKED')),
    PRIMARY KEY (tenant_id,provider_id,cluster_scope,namespace,source_id,key_id)
);

-- A source identity cannot be replaced or revived through candidate DML.
-- Rotation provisions a distinct key ID, while a revoked key stays recorded.
CREATE FUNCTION public.compute_facility_admission_source_guard() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF TG_OP <> 'UPDATE' THEN
        RAISE EXCEPTION 'facility admission source history cannot be deleted'
            USING ERRCODE = '55000';
    END IF;
    IF (to_jsonb(NEW) - 'state') IS DISTINCT FROM (to_jsonb(OLD) - 'state')
       OR (OLD.state = 'REVOKED' AND NEW.state <> 'REVOKED') THEN
        RAISE EXCEPTION 'facility admission source identity or revocation cannot be rewritten'
            USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER compute_facility_admission_source_row_guard
    BEFORE UPDATE OR DELETE ON public.compute_facility_admission_sources
    FOR EACH ROW EXECUTE FUNCTION public.compute_facility_admission_source_guard();
CREATE TRIGGER compute_facility_admission_source_truncate_guard
    BEFORE TRUNCATE ON public.compute_facility_admission_sources
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_admission_source_guard();

-- Historical, non-actuating Ready candidate only. This is not an execution
-- permit, allocation lifecycle, work queue or source of write authorization.
-- A new observation is required when an exact live decision basis changes.
CREATE TABLE public.compute_facility_admission_decisions (
    decision_id TEXT PRIMARY KEY CHECK (decision_id ~ '^sha256:[a-f0-9]{64}$'),
    tenant_id TEXT NOT NULL,
    workload_id TEXT NOT NULL,
    allocation_id TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    desired_generation BIGINT NOT NULL CHECK (desired_generation > 0),
    create_operation_id TEXT NOT NULL,
    cluster_scope TEXT NOT NULL,
    namespace TEXT NOT NULL,
    source_id TEXT NOT NULL,
    key_id TEXT NOT NULL,
    check_name TEXT NOT NULL,
    cluster_queue TEXT NOT NULL,
    job_uid TEXT NOT NULL CHECK (length(job_uid)>0),
    job_resource_version TEXT NOT NULL CHECK (length(job_resource_version)>0),
    kueue_workload_uid TEXT NOT NULL CHECK (length(kueue_workload_uid)>0),
    kueue_workload_resource_version TEXT NOT NULL CHECK (length(kueue_workload_resource_version)>0),
    observed_at TIMESTAMPTZ NOT NULL CHECK (isfinite(observed_at)),
    recorded_at TIMESTAMPTZ NOT NULL CHECK (isfinite(recorded_at) AND recorded_at >= observed_at),
    valid_until TIMESTAMPTZ NOT NULL CHECK (isfinite(valid_until) AND valid_until > recorded_at
        AND valid_until-observed_at <= interval '1 minute'),
    observation_payload BYTEA NOT NULL CHECK (octet_length(observation_payload) BETWEEN 1 AND 2097152),
    signature BYTEA NOT NULL CHECK (octet_length(signature)=64),
    basis_payload BYTEA NOT NULL CHECK (octet_length(basis_payload) BETWEEN 1 AND 1048576),
    basis_digest TEXT NOT NULL CHECK (basis_digest ~ '^sha256:[a-f0-9]{64}$'),
    FOREIGN KEY (allocation_id, workload_id, tenant_id, provider_id, desired_generation)
        REFERENCES public.compute_allocations (allocation_id, workload_id, tenant_id, provider_id, desired_generation),
    FOREIGN KEY (create_operation_id, workload_id, tenant_id, provider_id, desired_generation)
        REFERENCES public.compute_operations (compute_operation_id, workload_id, tenant_id, provider_id, desired_generation),
    FOREIGN KEY (tenant_id,provider_id,cluster_scope,namespace,source_id,key_id)
        REFERENCES public.compute_facility_admission_sources (tenant_id,provider_id,cluster_scope,namespace,source_id,key_id)
);

CREATE FUNCTION public.compute_facility_admission_decision_guard() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    RAISE EXCEPTION 'facility admission decision history cannot be rewritten'
        USING ERRCODE = '55000';
END;
$$;
CREATE TRIGGER compute_facility_admission_decision_row_guard
    BEFORE UPDATE OR DELETE ON public.compute_facility_admission_decisions
    FOR EACH ROW EXECUTE FUNCTION public.compute_facility_admission_decision_guard();
CREATE TRIGGER compute_facility_admission_decision_truncate_guard
    BEFORE TRUNCATE ON public.compute_facility_admission_decisions
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_admission_decision_guard();

-- Each entry preserves one immutable budget receipt on an existing Allocation.
-- RESERVED and COMMITTED remain charged until a persisted terminal release
-- result is consumed. RELEASED retains the receipt, but no longer charges.
-- No TTL reaper, public grant, or event dispatch here.
CREATE TABLE public.compute_facility_capacity_reservations (
    allocation_id TEXT NOT NULL,
    workload_id TEXT NOT NULL,
    tenant_id TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    desired_generation BIGINT NOT NULL CHECK (desired_generation > 0),
    create_operation_id TEXT NOT NULL,
    domain_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    domain_revision BIGINT NOT NULL CHECK (domain_revision > 0),
    watts BIGINT NOT NULL CHECK (watts > 0),
    evidence_digest TEXT NOT NULL CHECK (evidence_digest ~ '^sha256:[a-f0-9]{64}$'),
    evidence_valid_until TIMESTAMPTZ NOT NULL CHECK (isfinite(evidence_valid_until)),
    telemetry_mode TEXT NOT NULL CHECK (telemetry_mode IN ('FIXTURE','SIGNED')),
    telemetry_source_id TEXT NOT NULL,
    telemetry_key_digest TEXT NOT NULL,
    CHECK ((telemetry_mode='FIXTURE' AND telemetry_source_id='' AND telemetry_key_digest='')
        OR (telemetry_mode='SIGNED' AND length(telemetry_source_id) BETWEEN 1 AND 256
            AND telemetry_key_digest ~ '^sha256:[a-f0-9]{64}$')),
    qualification_evidence_type TEXT NOT NULL CHECK (qualification_evidence_type='REAL'),
    qualification_revision BIGINT NOT NULL CHECK (qualification_revision > 0),
    qualification_evidence_digest TEXT NOT NULL CHECK (qualification_evidence_digest ~ '^sha256:[a-f0-9]{64}$'),
    qualification_valid_until TIMESTAMPTZ NOT NULL CHECK (isfinite(qualification_valid_until)),
    qualification_watts BIGINT NOT NULL CHECK (qualification_watts >= watts),
    topology_revision BIGINT NOT NULL CHECK (topology_revision > 0),
    topology_evidence_digest TEXT NOT NULL CHECK (topology_evidence_digest ~ '^sha256:[a-f0-9]{64}$'),
    topology_valid_until TIMESTAMPTZ NOT NULL CHECK (isfinite(topology_valid_until)),
    topology_manifest_digest TEXT NOT NULL CHECK (topology_manifest_digest ~ '^sha256:[a-f0-9]{64}$'),
    signed_request_digest TEXT CHECK (signed_request_digest ~ '^sha256:[a-f0-9]{64}$'),
    signed_approval_receipt JSONB,
    CHECK ((signed_request_digest IS NULL) = (signed_approval_receipt IS NULL)),
    CHECK (signed_approval_receipt IS NULL OR ((jsonb_typeof(signed_approval_receipt)='object'
        AND signed_approval_receipt->>'version'='ccp-facility-approval-receipt-v1'
        AND CASE WHEN jsonb_typeof(signed_approval_receipt->'signers')='array'
            THEN jsonb_array_length(signed_approval_receipt->'signers')=4 ELSE FALSE END
        AND length(signed_approval_receipt->>'facility_id')>0
        AND length(signed_approval_receipt->>'topology_revision')>0
        AND signed_approval_receipt->>'topology_digest' ~ '^sha256:[a-f0-9]{64}$'
        AND signed_approval_receipt->>'mapping_digest' ~ '^sha256:[a-f0-9]{64}$'
        AND length(signed_approval_receipt->>'authority_id')>0
        AND signed_approval_receipt->>'evidence_digest' ~ '^sha256:[a-f0-9]{64}$'
        AND (signed_approval_receipt->>'approved_at')::timestamptz <= reserved_at
        AND reserved_at < (signed_approval_receipt->>'valid_until')::timestamptz
        AND isfinite((signed_approval_receipt->>'approved_at')::timestamptz)
        AND isfinite((signed_approval_receipt->>'valid_until')::timestamptz)) IS TRUE)),
    reserved_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    state TEXT NOT NULL DEFAULT 'RESERVED' CHECK (state IN ('RESERVED','COMMITTED','RELEASED')),
    committed_at TIMESTAMPTZ,
    -- The original reservation receipt remains immutable. Commitment pins
    -- the current independently verified telemetry, which may be newer.
    commit_domain_revision BIGINT CHECK (commit_domain_revision>=domain_revision),
    commit_evidence_digest TEXT CHECK (commit_evidence_digest ~ '^sha256:[a-f0-9]{64}$'),
    commit_evidence_valid_until TIMESTAMPTZ CHECK (isfinite(commit_evidence_valid_until)),
    released_at TIMESTAMPTZ,
    release_event_id TEXT,
    release_evidence_digest TEXT,
    PRIMARY KEY (allocation_id, domain_id, kind),
    FOREIGN KEY (allocation_id, workload_id, tenant_id, provider_id, desired_generation)
        REFERENCES public.compute_allocations (allocation_id, workload_id, tenant_id, provider_id, desired_generation),
    FOREIGN KEY (create_operation_id, workload_id, tenant_id, provider_id, desired_generation)
        REFERENCES public.compute_operations (compute_operation_id, workload_id, tenant_id, provider_id, desired_generation),
    FOREIGN KEY (domain_id, kind)
        REFERENCES public.compute_facility_capacity_domains (domain_id, kind),
    CHECK (reserved_at < evidence_valid_until AND reserved_at < qualification_valid_until AND reserved_at < topology_valid_until),
    CHECK (num_nonnulls(committed_at,commit_domain_revision,commit_evidence_digest,commit_evidence_valid_until) IN (0,4)),
    CHECK (commit_domain_revision IS NULL OR
           (telemetry_mode='SIGNED' AND commit_domain_revision>domain_revision) OR
           (commit_domain_revision=domain_revision AND commit_evidence_digest=evidence_digest
            AND commit_evidence_valid_until=evidence_valid_until)),
    CHECK (committed_at IS NULL OR (isfinite(committed_at)
           AND reserved_at <= committed_at AND committed_at < commit_evidence_valid_until
           AND committed_at < qualification_valid_until AND committed_at < topology_valid_until)),
    CHECK ((state='RESERVED' AND committed_at IS NULL) OR
           (state='COMMITTED' AND committed_at IS NOT NULL) OR state='RELEASED'),
    CHECK ((state<>'RELEASED' AND released_at IS NULL AND release_event_id IS NULL
            AND release_evidence_digest IS NULL) OR
           (state='RELEASED' AND released_at IS NOT NULL AND isfinite(released_at)
            AND reserved_at <= released_at AND (committed_at IS NULL OR committed_at <= released_at)
            AND release_event_id IS NOT NULL AND release_event_id ~ '^sha256:[a-f0-9]{64}$'
            AND release_evidence_digest IS NOT NULL AND release_evidence_digest ~ '^sha256:[a-f0-9]{64}$'))
);
-- Candidate signed request provenance must not be replaced after a hold.
-- This guard is not a privilege boundary or a signed commit/release protocol.
CREATE FUNCTION public.compute_facility_signed_request_guard() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF OLD.signed_request_digest IS DISTINCT FROM NEW.signed_request_digest
       OR OLD.signed_approval_receipt IS DISTINCT FROM NEW.signed_approval_receipt THEN
        RAISE EXCEPTION 'signed facility request provenance is immutable' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER compute_facility_signed_request_guard
    BEFORE UPDATE OF signed_request_digest,signed_approval_receipt ON public.compute_facility_capacity_reservations
    FOR EACH ROW EXECUTE FUNCTION public.compute_facility_signed_request_guard();
REVOKE ALL ON FUNCTION public.compute_facility_signed_request_guard() FROM PUBLIC;

CREATE INDEX compute_facility_reservations_by_domain
    ON public.compute_facility_capacity_reservations(domain_id, kind);

-- Accounting is derived from the existing commitment AND live CREATE state.
-- UNKNOWN stays held like RESERVED, including FAILED and SUPERSEDED; a
-- dispatch without a prior commitment cannot create a commitment by itself.
CREATE VIEW public.compute_facility_capacity_accounting AS
SELECT r.allocation_id, r.domain_id, r.kind, r.watts,
    CASE
        WHEN r.state='RELEASED' THEN 'RELEASED'
        WHEN c.status IN ('UNKNOWN','RECONCILING','FAILED','MANUAL_REVIEW','SUPERSEDED')
          OR (c.status IN ('PENDING','LEASED') AND c.fence_token > 1)
          OR (r.state='RESERVED' AND c.status IN ('IN_FLIGHT','SUCCEEDED')) THEN 'UNKNOWN'
        ELSE r.state
    END AS accounting_state
FROM public.compute_facility_capacity_reservations r
JOIN public.compute_operations c ON c.compute_operation_id=r.create_operation_id;

-- Audit projections are not an admission or release authority. One version
-- can have both a RESERVED and a COMMITTED observation before dispatch.
CREATE TABLE public.compute_facility_capacity_observations (
    allocation_id TEXT NOT NULL,
    workload_id TEXT NOT NULL,
    tenant_id TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    desired_generation BIGINT NOT NULL CHECK (desired_generation > 0),
    create_operation_id TEXT NOT NULL,
    operation_version BIGINT NOT NULL CHECK (operation_version > 0),
    fence_token BIGINT NOT NULL CHECK (fence_token >= 0),
    operation_status TEXT NOT NULL CHECK (operation_status IN ('PENDING','LEASED','IN_FLIGHT','UNKNOWN','RECONCILING','SUCCEEDED','FAILED','MANUAL_REVIEW','SUPERSEDED')),
    reservation_state TEXT NOT NULL CHECK (reservation_state IN ('RESERVED','COMMITTED')),
    accounting_state TEXT NOT NULL CHECK (accounting_state IN ('RESERVED','COMMITTED','UNKNOWN')),
    observed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (allocation_id, operation_version, reservation_state),
    FOREIGN KEY (allocation_id, workload_id, tenant_id, provider_id, desired_generation)
        REFERENCES public.compute_allocations (allocation_id, workload_id, tenant_id, provider_id, desired_generation),
    FOREIGN KEY (create_operation_id, workload_id, tenant_id, provider_id, desired_generation)
        REFERENCES public.compute_operations (compute_operation_id, workload_id, tenant_id, provider_id, desired_generation),
    CHECK (accounting_state='UNKNOWN' OR accounting_state=reservation_state)
);

REVOKE ALL ON public.compute_facility_capacity_domains,
    public.compute_facility_telemetry_sources,
    public.compute_facility_telemetry_samples,
    public.compute_facility_placement_envelopes,
    public.compute_facility_capacity_reservations,
    public.compute_facility_capacity_accounting,
    public.compute_facility_capacity_observations,
    public.compute_facility_admission_sources,
    public.compute_facility_admission_decisions FROM PUBLIC;
REVOKE ALL ON FUNCTION public.compute_facility_admission_source_guard(),
    public.compute_facility_admission_decision_guard() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.compute_facility_telemetry_mode_guard(),
    public.compute_facility_telemetry_source_guard() FROM PUBLIC;
