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
    PRIMARY KEY (domain_id, kind)
);

-- Each immutable entry is one RESERVED budget on an existing Allocation.
-- No release/commit mutator, TTL reaper, public grant, or event dispatch here.
-- Every reservation remains charged until a separately reviewed authority
-- for state transitions is implemented; expiry of source evidence is not release.
CREATE TABLE public.compute_facility_capacity_reservations (
    allocation_id TEXT NOT NULL,
    workload_id TEXT NOT NULL,
    tenant_id TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    desired_generation BIGINT NOT NULL CHECK (desired_generation > 0),
    domain_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    domain_revision BIGINT NOT NULL CHECK (domain_revision > 0),
    watts BIGINT NOT NULL CHECK (watts > 0),
    evidence_digest TEXT NOT NULL CHECK (evidence_digest ~ '^sha256:[a-f0-9]{64}$'),
    evidence_valid_until TIMESTAMPTZ NOT NULL CHECK (isfinite(evidence_valid_until)),
    reserved_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (allocation_id, domain_id, kind),
    FOREIGN KEY (allocation_id, workload_id, tenant_id, provider_id, desired_generation)
        REFERENCES public.compute_allocations (allocation_id, workload_id, tenant_id, provider_id, desired_generation),
    FOREIGN KEY (domain_id, kind)
        REFERENCES public.compute_facility_capacity_domains (domain_id, kind),
    CHECK (reserved_at < evidence_valid_until)
);
CREATE INDEX compute_facility_reservations_by_domain
    ON public.compute_facility_capacity_reservations(domain_id, kind);

REVOKE ALL ON public.compute_facility_capacity_domains,
    public.compute_facility_capacity_reservations FROM PUBLIC;
