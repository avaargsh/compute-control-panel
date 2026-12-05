-- Experimental, disposable database only. Not a numbered migration, not a
-- production API or permission grant. Existing CCP allocations remain the
-- authority; these append-only-by-contract records only model shadow holds.
CREATE SCHEMA ccp_thermal_shadow_candidate;
REVOKE ALL ON SCHEMA ccp_thermal_shadow_candidate FROM PUBLIC;

-- Exactly one independently installed, frozen signed budget per facility.
-- Facility/source identities must be globally unique physical routes, not
-- tenant namespaces. No budget rotation, renewal or hold release in Phase 4B2.
CREATE TABLE ccp_thermal_shadow_candidate.facility_budgets (
    facility_id text PRIMARY KEY CHECK (facility_id ~ '^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,127}$'),
    topology_revision text NOT NULL CHECK (topology_revision ~ '^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,127}$'),
    budget_revision text NOT NULL CHECK (budget_revision ~ '^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,127}$'),
    budget_sha256 text NOT NULL CHECK (budget_sha256 ~ '^sha256:[a-f0-9]{64}$'),
    expires_at timestamptz NOT NULL CHECK (pg_catalog.isfinite(expires_at)),
    UNIQUE (facility_id, topology_revision, budget_revision, budget_sha256)
);

CREATE TABLE ccp_thermal_shadow_candidate.reservations (
    allocation_id text PRIMARY KEY,
    tenant_id text NOT NULL,
    workload_id text NOT NULL,
    provider_id text NOT NULL,
    generation bigint NOT NULL CHECK (generation > 0),
    create_operation_id text NOT NULL UNIQUE,
    workload_version bigint NOT NULL CHECK (workload_version > 0),
    allocation_version bigint NOT NULL CHECK (allocation_version > 0),
    facility_id text NOT NULL,
    topology_revision text NOT NULL,
    budget_revision text NOT NULL,
    budget_sha256 text NOT NULL,
    demand_sha256 text NOT NULL CHECK (demand_sha256 ~ '^sha256:[a-f0-9]{64}$'),
    -- Historical exact signing bytes, not credentials. The digest binds the
    -- allocation/host demand; signature trust is checked independently.
    demand_payload bytea NOT NULL CHECK (octet_length(demand_payload) > 0),
    demand_signature bytea NOT NULL CHECK (octet_length(demand_signature) = 64),
    host_charges jsonb NOT NULL CHECK (CASE WHEN pg_catalog.jsonb_typeof(host_charges)='array'
        THEN pg_catalog.jsonb_array_length(host_charges) > 0 ELSE FALSE END),
    CHECK (demand_sha256 = 'sha256:' || pg_catalog.encode(pg_catalog.sha256(demand_payload),'hex')),
    recorded_at timestamptz NOT NULL CHECK (pg_catalog.isfinite(recorded_at)),
    evidence_expires_at timestamptz NOT NULL CHECK (pg_catalog.isfinite(evidence_expires_at)),
    CHECK (recorded_at < evidence_expires_at),
    UNIQUE (allocation_id, facility_id),
    FOREIGN KEY (allocation_id, workload_id, tenant_id, provider_id, generation)
        REFERENCES public.compute_allocations(allocation_id, workload_id, tenant_id, provider_id, desired_generation),
    FOREIGN KEY (create_operation_id, workload_id, tenant_id, provider_id, generation)
        REFERENCES public.compute_operations(compute_operation_id, workload_id, tenant_id, provider_id, desired_generation),
    FOREIGN KEY (facility_id, topology_revision, budget_revision, budget_sha256)
        REFERENCES ccp_thermal_shadow_candidate.facility_budgets(facility_id, topology_revision, budget_revision, budget_sha256)
);

CREATE TABLE ccp_thermal_shadow_candidate.charges (
    allocation_id text NOT NULL,
    facility_id text NOT NULL,
    scope_kind text NOT NULL,
    domain_id text NOT NULL,
    source_id text NOT NULL,
    cdu_id text NOT NULL,
    watts bigint NOT NULL CHECK (watts > 0),
    PRIMARY KEY (allocation_id, scope_kind, domain_id, source_id, cdu_id),
    FOREIGN KEY (allocation_id, facility_id)
        REFERENCES ccp_thermal_shadow_candidate.reservations(allocation_id, facility_id),
    CHECK (
        (scope_kind='facility' AND domain_id='' AND source_id='' AND cdu_id='')
        OR (scope_kind='cooling-domain' AND domain_id ~ '^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,127}$' AND source_id='' AND cdu_id='')
        OR (scope_kind='cdu' AND domain_id='' AND source_id ~ '^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,127}$' AND cdu_id ~ '^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,127}$')
    )
);
CREATE INDEX thermal_shadow_charges_facility_scope
    ON ccp_thermal_shadow_candidate.charges(facility_id, scope_kind, domain_id, source_id, cdu_id);
REVOKE ALL ON ALL TABLES IN SCHEMA ccp_thermal_shadow_candidate FROM PUBLIC;

-- Phase 4B3A: a journal of successful per-device release preflights. This
-- table is deliberately NOT consulted when accounting shadow charges.
CREATE TABLE ccp_thermal_shadow_candidate.release_preflights (
    cluster_id text NOT NULL,
    source_id text NOT NULL,
    event_id text NOT NULL,
    allocation_id text NOT NULL,
    facility_id text NOT NULL,
    delete_operation_id text NOT NULL REFERENCES public.compute_operations(compute_operation_id),
    delete_generation bigint NOT NULL CHECK (delete_generation > 0),
    workload_version bigint NOT NULL CHECK (workload_version > 0),
    allocation_version bigint NOT NULL CHECK (allocation_version > 0),
    create_version bigint NOT NULL CHECK (create_version > 0),
    delete_version bigint NOT NULL CHECK (delete_version > 0),
    absence_observation_id text NOT NULL REFERENCES public.compute_resource_observations(observation_id),
    receipt_record_digest text NOT NULL CHECK (receipt_record_digest ~ '^sha256:[a-f0-9]{64}$'),
    recorded_at timestamptz NOT NULL CHECK (pg_catalog.isfinite(recorded_at)),
    PRIMARY KEY (cluster_id, source_id, event_id),
    FOREIGN KEY (allocation_id, facility_id)
        REFERENCES ccp_thermal_shadow_candidate.reservations(allocation_id, facility_id),
    FOREIGN KEY (cluster_id, source_id, event_id)
        REFERENCES public.dra_unprepare_receipt_journal(cluster_id, source_id, event_id)
);
CREATE INDEX thermal_shadow_preflight_allocation
    ON ccp_thermal_shadow_candidate.release_preflights(allocation_id);
REVOKE ALL ON ccp_thermal_shadow_candidate.release_preflights FROM PUBLIC;

-- Preserve the accounting and preflight history. No lifecycle refund or
-- rewrite path exists. These guards do not restrict a privileged DDL owner.
CREATE FUNCTION ccp_thermal_shadow_candidate.reject_history_mutation()
RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,pg_temp AS $guard$
BEGIN
    RAISE EXCEPTION 'thermal shadow history is immutable' USING ERRCODE='55000';
END;
$guard$;
REVOKE ALL ON FUNCTION ccp_thermal_shadow_candidate.reject_history_mutation() FROM PUBLIC;
DO $guards$
DECLARE relation_name text;
BEGIN
    FOREACH relation_name IN ARRAY ARRAY['reservations','charges','release_preflights'] LOOP
        EXECUTE pg_catalog.format(
            'CREATE TRIGGER thermal_history_no_rewrite BEFORE UPDATE OR DELETE ON ccp_thermal_shadow_candidate.%I FOR EACH ROW EXECUTE FUNCTION ccp_thermal_shadow_candidate.reject_history_mutation()', relation_name);
        EXECUTE pg_catalog.format(
            'CREATE TRIGGER thermal_history_no_truncate BEFORE TRUNCATE ON ccp_thermal_shadow_candidate.%I FOR EACH STATEMENT EXECUTE FUNCTION ccp_thermal_shadow_candidate.reject_history_mutation()', relation_name);
        EXECUTE pg_catalog.format('ALTER TABLE ccp_thermal_shadow_candidate.%I ENABLE ALWAYS TRIGGER thermal_history_no_rewrite', relation_name);
        EXECUTE pg_catalog.format('ALTER TABLE ccp_thermal_shadow_candidate.%I ENABLE ALWAYS TRIGGER thermal_history_no_truncate', relation_name);
    END LOOP;
END;
$guards$;
