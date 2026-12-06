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
    -- Joint facilities must be provisioned as such at creation. No mode
    -- switch or pin rotation; thermal-only writers must reject this mode.
    joint_topology_sha256 text,
    power_budget_revision text,
    power_budget_sha256 text,
    power_expires_at timestamptz,
    CHECK (
        (joint_topology_sha256 IS NULL AND power_budget_revision IS NULL AND power_budget_sha256 IS NULL AND power_expires_at IS NULL)
        OR (joint_topology_sha256 IS NOT NULL AND joint_topology_sha256 ~ '^sha256:[a-f0-9]{64}$'
            AND power_budget_revision IS NOT NULL AND power_budget_revision ~ '^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,127}$'
            AND power_budget_sha256 IS NOT NULL AND power_budget_sha256 ~ '^sha256:[a-f0-9]{64}$'
            AND power_expires_at IS NOT NULL AND pg_catalog.isfinite(power_expires_at))
    ),
    UNIQUE (facility_id, topology_revision, budget_revision, budget_sha256),
    UNIQUE (facility_id, joint_topology_sha256, power_budget_revision, power_budget_sha256)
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
-- Joint evidence extends the one existing Allocation hold: not a second
-- reservation namespace. All writes share the same facility row mutex.
CREATE TABLE ccp_thermal_shadow_candidate.joint_evidence (
    allocation_id text PRIMARY KEY,
    facility_id text NOT NULL,
    topology_sha256 text NOT NULL,
    power_budget_revision text NOT NULL,
    power_budget_sha256 text NOT NULL,
    power_demand_sha256 text NOT NULL,
    power_budget_payload bytea NOT NULL CHECK (octet_length(power_budget_payload) > 0),
    power_budget_signature bytea NOT NULL CHECK (octet_length(power_budget_signature) = 64),
    power_demand_payload bytea NOT NULL CHECK (octet_length(power_demand_payload) > 0),
    power_demand_signature bytea NOT NULL CHECK (octet_length(power_demand_signature) = 64),
    power_host_charges jsonb NOT NULL CHECK (CASE WHEN pg_catalog.jsonb_typeof(power_host_charges)='array'
        THEN pg_catalog.jsonb_array_length(power_host_charges) > 0 ELSE FALSE END),
    CHECK (power_budget_sha256 = 'sha256:' || pg_catalog.encode(pg_catalog.sha256(power_budget_payload),'hex')),
    CHECK (power_demand_sha256 = 'sha256:' || pg_catalog.encode(pg_catalog.sha256(power_demand_payload),'hex')),
    UNIQUE (allocation_id, facility_id),
    FOREIGN KEY (allocation_id, facility_id)
        REFERENCES ccp_thermal_shadow_candidate.reservations(allocation_id, facility_id),
    FOREIGN KEY (facility_id, topology_sha256, power_budget_revision, power_budget_sha256)
        REFERENCES ccp_thermal_shadow_candidate.facility_budgets(facility_id, joint_topology_sha256, power_budget_revision, power_budget_sha256)
);
CREATE TABLE ccp_thermal_shadow_candidate.power_charges (
    allocation_id text NOT NULL,
    facility_id text NOT NULL,
    scope_kind text NOT NULL,
    scope_id text NOT NULL,
    watts bigint NOT NULL CHECK (watts > 0),
    PRIMARY KEY (allocation_id, scope_kind, scope_id),
    FOREIGN KEY (allocation_id, facility_id)
        REFERENCES ccp_thermal_shadow_candidate.joint_evidence(allocation_id, facility_id),
    CHECK ((scope_kind='facility' AND scope_id='')
        OR (scope_kind IN ('rack','power-domain') AND scope_id ~ '^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,127}$'))
);
CREATE INDEX thermal_shadow_power_charges_facility_scope
    ON ccp_thermal_shadow_candidate.power_charges(facility_id, scope_kind, scope_id);
-- Defer complete-manifest checks until commit so charge rows may be written
-- after the base reservation insert. Even an older thermal-only writer
-- cannot commit against a joint-mode pin. Trigger on charge inserts too:
-- append-only history must not grow beyond its original host manifests.
CREATE FUNCTION ccp_thermal_shadow_candidate.require_joint_evidence()
RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,pg_temp AS $guard$
BEGIN
    IF EXISTS (
        SELECT 1 FROM ccp_thermal_shadow_candidate.facility_budgets b
        WHERE b.facility_id=NEW.facility_id AND b.joint_topology_sha256 IS NOT NULL
    ) THEN
        IF NOT EXISTS (
            SELECT 1 FROM ccp_thermal_shadow_candidate.joint_evidence j
            WHERE j.allocation_id=NEW.allocation_id AND j.facility_id=NEW.facility_id
        ) THEN
            RAISE EXCEPTION 'joint shadow hold requires electrical evidence' USING ERRCODE='23514';
        END IF;
        -- The normalized electrical rows must account for the full
        -- persisted host manifest. Signature and topology trust still
        -- originate from the independently verified receipt, not SQL.
        IF EXISTS (
            WITH expected AS (
                SELECT item->'Scope'->>'Kind' AS scope_kind, item->'Scope'->>'ID' AS scope_id,
                    sum((item->>'Watts')::bigint) AS watts
                FROM ccp_thermal_shadow_candidate.joint_evidence j
                CROSS JOIN LATERAL pg_catalog.jsonb_array_elements(j.power_host_charges) AS e(item)
                WHERE j.allocation_id=NEW.allocation_id AND j.facility_id=NEW.facility_id
                GROUP BY 1,2
            ), actual AS (
                SELECT scope_kind,scope_id,watts
                FROM ccp_thermal_shadow_candidate.power_charges
                WHERE allocation_id=NEW.allocation_id AND facility_id=NEW.facility_id
            )
            SELECT 1 FROM expected e FULL JOIN actual a USING (scope_kind,scope_id)
            WHERE e.scope_kind IS NULL OR a.scope_kind IS NULL OR e.watts IS DISTINCT FROM a.watts
        ) THEN
            RAISE EXCEPTION 'joint shadow hold electrical charge manifest mismatch' USING ERRCODE='23514';
        END IF;
    END IF;
    -- Cooling is conserved in both legacy thermal-only and joint mode.
    IF EXISTS (
        WITH expected AS (
            SELECT item->'Scope'->>'Kind' AS scope_kind, item->'Scope'->>'DomainID' AS domain_id,
                item->'Scope'->>'SourceID' AS source_id, item->'Scope'->>'CDUID' AS cdu_id,
                sum((item->>'Watts')::bigint) AS watts
            FROM ccp_thermal_shadow_candidate.reservations h
            CROSS JOIN LATERAL pg_catalog.jsonb_array_elements(h.host_charges) AS e(item)
            WHERE h.allocation_id=NEW.allocation_id AND h.facility_id=NEW.facility_id
            GROUP BY 1,2,3,4
        ), actual AS (
            SELECT scope_kind,domain_id,source_id,cdu_id,watts
            FROM ccp_thermal_shadow_candidate.charges
            WHERE allocation_id=NEW.allocation_id AND facility_id=NEW.facility_id
        )
        SELECT 1 FROM expected e FULL JOIN actual a USING (scope_kind,domain_id,source_id,cdu_id)
        WHERE e.scope_kind IS NULL OR a.scope_kind IS NULL OR e.watts IS DISTINCT FROM a.watts
    ) THEN
        RAISE EXCEPTION 'shadow hold cooling charge manifest mismatch' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
END;
$guard$;
REVOKE ALL ON FUNCTION ccp_thermal_shadow_candidate.require_joint_evidence() FROM PUBLIC;
CREATE CONSTRAINT TRIGGER thermal_joint_requires_evidence
    AFTER INSERT ON ccp_thermal_shadow_candidate.reservations
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION ccp_thermal_shadow_candidate.require_joint_evidence();
ALTER TABLE ccp_thermal_shadow_candidate.reservations ENABLE ALWAYS TRIGGER thermal_joint_requires_evidence;
-- Protect late INSERTs after the original reservation has committed.
-- The same deferred final-state check prevents surplus rows.
CREATE CONSTRAINT TRIGGER thermal_cooling_manifest
    AFTER INSERT ON ccp_thermal_shadow_candidate.charges
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION ccp_thermal_shadow_candidate.require_joint_evidence();
ALTER TABLE ccp_thermal_shadow_candidate.charges ENABLE ALWAYS TRIGGER thermal_cooling_manifest;
CREATE CONSTRAINT TRIGGER thermal_joint_power_manifest
    AFTER INSERT ON ccp_thermal_shadow_candidate.power_charges
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION ccp_thermal_shadow_candidate.require_joint_evidence();
ALTER TABLE ccp_thermal_shadow_candidate.power_charges ENABLE ALWAYS TRIGGER thermal_joint_power_manifest;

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
    FOREACH relation_name IN ARRAY ARRAY['facility_budgets','reservations','charges','joint_evidence','power_charges','release_preflights'] LOOP
        EXECUTE pg_catalog.format(
            'CREATE TRIGGER thermal_history_no_rewrite BEFORE UPDATE OR DELETE ON ccp_thermal_shadow_candidate.%I FOR EACH ROW EXECUTE FUNCTION ccp_thermal_shadow_candidate.reject_history_mutation()', relation_name);
        EXECUTE pg_catalog.format(
            'CREATE TRIGGER thermal_history_no_truncate BEFORE TRUNCATE ON ccp_thermal_shadow_candidate.%I FOR EACH STATEMENT EXECUTE FUNCTION ccp_thermal_shadow_candidate.reject_history_mutation()', relation_name);
        EXECUTE pg_catalog.format('ALTER TABLE ccp_thermal_shadow_candidate.%I ENABLE ALWAYS TRIGGER thermal_history_no_rewrite', relation_name);
        EXECUTE pg_catalog.format('ALTER TABLE ccp_thermal_shadow_candidate.%I ENABLE ALWAYS TRIGGER thermal_history_no_truncate', relation_name);
    END LOOP;
END;
$guards$;
