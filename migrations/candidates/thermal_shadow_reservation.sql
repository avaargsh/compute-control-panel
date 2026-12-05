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
