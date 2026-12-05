-- Candidate only: apply in an isolated, migrated PostgreSQL 16+ database
-- after the DBA independently provisions ccp_delete_worker as restricted
-- NOLOGIN. Do not include this in the default migration/release chain.
-- Each runtime LOGIN must be separately provisioned with only this group's
-- privileges (INHERIT TRUE, SET FALSE, ADMIN FALSE), no ownership, elevated
-- attributes or unrelated direct grants. The DBA owns the login/tenant map.
DO $preflight$
DECLARE
    worker_oid oid;
BEGIN
    SELECT oid INTO worker_oid FROM pg_catalog.pg_roles
    WHERE rolname='ccp_delete_worker' AND NOT rolcanlogin AND NOT rolsuper
      AND NOT rolinherit AND NOT rolcreatedb AND NOT rolcreaterole
      AND NOT rolreplication AND NOT rolbypassrls;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'restricted NOLOGIN ccp_delete_worker must be independently provisioned';
    END IF;
    IF EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members WHERE member=worker_oid)
       OR EXISTS (SELECT 1 FROM pg_catalog.pg_database WHERE datdba=worker_oid)
       OR EXISTS (SELECT 1 FROM pg_catalog.pg_namespace WHERE nspowner=worker_oid)
       OR EXISTS (SELECT 1 FROM pg_catalog.pg_class WHERE relowner=worker_oid)
       OR EXISTS (SELECT 1 FROM pg_catalog.pg_proc WHERE proowner=worker_oid)
       OR pg_catalog.has_database_privilege(worker_oid,pg_catalog.current_database(),'CREATE')
       OR pg_catalog.has_schema_privilege(worker_oid,'public','CREATE')
       OR EXISTS (SELECT 1 FROM pg_catalog.pg_class c CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) a WHERE a.grantee=worker_oid)
       OR EXISTS (SELECT 1 FROM pg_catalog.pg_attribute c CROSS JOIN LATERAL pg_catalog.aclexplode(c.attacl) a WHERE a.grantee=worker_oid) THEN
        RAISE EXCEPTION 'DELETE worker group has unexpected memberships, ownership or relation grants';
    END IF;
END;
$preflight$;

CREATE TABLE public.compute_delete_worker_tenants (
    login_role oid PRIMARY KEY,
    login_name name NOT NULL UNIQUE,
    tenant_id text NOT NULL CHECK (tenant_id<>'' AND tenant_id=btrim(tenant_id) AND length(tenant_id)<=256)
);
REVOKE ALL ON public.compute_delete_worker_tenants FROM PUBLIC, ccp_delete_worker;

-- Neither a connection-pool GUC nor SET ROLE can select a tenant. Require
-- the original DB login's OID AND name; an unmapped/recreated login fails closed.
CREATE FUNCTION public.compute_delete_worker_tenant() RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,pg_temp
AS $scope$
    SELECT tenant_id FROM public.compute_delete_worker_tenants
    WHERE login_role=session_user::text::regrole::oid AND login_name=session_user
$scope$;
REVOKE ALL ON FUNCTION public.compute_delete_worker_tenant() FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO ccp_delete_worker;
GRANT EXECUTE ON FUNCTION public.compute_delete_worker_tenant() TO ccp_delete_worker;

-- Preserve existing non-worker ACLs on these previously non-RLS tables.
-- The worker's session identity can never use the non-worker policy, even
-- through SET ROLE. Reject pre-existing RLS instead of changing its meaning.
DO $policies$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['compute_operations','compute_workloads','compute_allocations',
        'compute_outbox_events','compute_resource_observations','compute_providers'] LOOP
        IF EXISTS (SELECT 1 FROM pg_catalog.pg_class
            WHERE oid=pg_catalog.to_regclass('public.'||t) AND relrowsecurity)
           OR EXISTS (SELECT 1 FROM pg_catalog.pg_policy
            WHERE polrelid=pg_catalog.to_regclass('public.'||t)) THEN
            RAISE EXCEPTION 'DELETE worker candidate requires an unmodified RLS baseline: %',t;
        END IF;
        EXECUTE format('ALTER TABLE public.%I ENABLE ROW LEVEL SECURITY',t);
        EXECUTE format('CREATE POLICY delete_worker_existing_acl ON public.%I FOR ALL TO PUBLIC
            USING (NOT pg_catalog.pg_has_role(session_user,''ccp_delete_worker'',''MEMBER''))
            WITH CHECK (NOT pg_catalog.pg_has_role(session_user,''ccp_delete_worker'',''MEMBER''))',t);
        IF t<>'compute_providers' THEN
            EXECUTE format('CREATE POLICY delete_worker_tenant_read ON public.%I FOR SELECT TO ccp_delete_worker
                USING (tenant_id=public.compute_delete_worker_tenant())',t);
        END IF;
    END LOOP;
END;
$policies$;

-- PostgreSQL FOR SHARE needs UPDATE privilege on at least one column and a
-- visible UPDATE policy; WITH CHECK(false) disallows even a no-op UPDATE.
-- The worker has no privilege on actual Workload/Allocation state columns.
GRANT SELECT (tenant_id,workload_id,desired_generation,desired_state,observed_phase,latest_allocation_id),
    UPDATE (updated_at) ON public.compute_workloads TO ccp_delete_worker;
GRANT SELECT (tenant_id,allocation_id,workload_id,provider_id,desired_generation,phase),
    UPDATE (updated_at) ON public.compute_allocations TO ccp_delete_worker;
CREATE POLICY delete_worker_workload_lock ON public.compute_workloads FOR UPDATE TO ccp_delete_worker
    USING (tenant_id=public.compute_delete_worker_tenant()) WITH CHECK (false);
CREATE POLICY delete_worker_allocation_lock ON public.compute_allocations FOR UPDATE TO ccp_delete_worker
    USING (tenant_id=public.compute_delete_worker_tenant()) WITH CHECK (false);

GRANT SELECT ON public.compute_providers TO ccp_delete_worker;
CREATE POLICY delete_worker_provider_read ON public.compute_providers FOR SELECT TO ccp_delete_worker
    USING (EXISTS (SELECT 1 FROM public.compute_operations o
        WHERE o.tenant_id=public.compute_delete_worker_tenant() AND o.provider_id=compute_providers.provider_id));
GRANT SELECT (compute_operation_id,tenant_id,workload_id,allocation_id,provider_id,idempotency_key,
    provider_request_digest,desired_generation,version,fence_token,operation_kind,status,lease_owner,
    lease_expires_at,target_resource_id,target_resource_uid,provider_resource_id,provider_resource_uid,
    error_code,manual_review_code,cleanup_required,reconcile_required,updated_at),
    UPDATE (version,fence_token,status,lease_owner,lease_expires_at,provider_resource_id,provider_resource_uid,
    error_code,manual_review_code,cleanup_required,reconcile_required,updated_at)
    ON public.compute_operations TO ccp_delete_worker;
GRANT SELECT (event_id,producer,event_type,schema_version,tenant_id,aggregate_type,aggregate_id,
    aggregate_version,correlation_id,causation_id,payload),
    INSERT (event_id,producer,event_type,schema_version,tenant_id,aggregate_type,aggregate_id,
    aggregate_version,occurred_at,correlation_id,causation_id,payload,delivery_state)
    ON public.compute_outbox_events TO ccp_delete_worker;

-- The role cannot insert/modify either acceptance event. This predicate
-- narrows its mutable operations to an already committed causal DELETE pair.
-- Exact historical CREATE verification, UID/generation CAS and the legal
-- transition/evidence protocol remain in the trusted Go dispatcher.
CREATE FUNCTION public.compute_delete_worker_accepted(p_tenant text,p_operation text) RETURNS boolean
LANGUAGE sql STABLE SECURITY INVOKER SET search_path=pg_catalog,pg_temp
AS $accepted$
    SELECT p_tenant=public.compute_delete_worker_tenant() AND EXISTS (
        SELECT 1 FROM public.compute_outbox_events d
        JOIN public.compute_outbox_events w ON w.event_id=d.causation_id
          AND w.tenant_id=d.tenant_id AND w.producer=d.producer AND w.correlation_id=d.correlation_id
          AND w.payload=d.payload
        WHERE d.tenant_id=p_tenant AND d.aggregate_id=p_operation
          AND d.producer='compute-control-panel' AND d.aggregate_type='compute_operation'
          AND d.aggregate_version=1 AND d.event_type='compute.operation.pending.v1' AND d.schema_version=1
          AND d.payload->>'operation_kind'='DELETE' AND d.payload->>'operation_id'=p_operation
          AND d.payload->>'create_operation_id'<>'' AND d.payload->>'create_operation_id' NOT LIKE 'pd-operation-%'
          AND d.payload->>'historical_allocation_id'<>''
          AND w.aggregate_type='compute_workload' AND w.aggregate_id=d.payload->>'workload_id'
          AND w.event_type='compute.workload.delete_requested.v1' AND w.schema_version=1 AND w.causation_id IS NULL)
$accepted$;
REVOKE ALL ON FUNCTION public.compute_delete_worker_accepted(text,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.compute_delete_worker_accepted(text,text) TO ccp_delete_worker;

CREATE POLICY delete_worker_operation_update ON public.compute_operations FOR UPDATE TO ccp_delete_worker
    USING (tenant_id=public.compute_delete_worker_tenant() AND operation_kind='DELETE'
        AND desired_generation>1 AND allocation_id IS NULL AND compute_operation_id NOT LIKE 'pd-operation-%'
        AND status IN ('PENDING','LEASED','IN_FLIGHT','UNKNOWN','RECONCILING')
        AND public.compute_delete_worker_accepted(tenant_id,compute_operation_id))
    WITH CHECK (tenant_id=public.compute_delete_worker_tenant() AND operation_kind='DELETE'
        AND desired_generation>1 AND allocation_id IS NULL AND compute_operation_id NOT LIKE 'pd-operation-%'
        AND public.compute_delete_worker_accepted(tenant_id,compute_operation_id));

-- Append only provider inspection for a reconciling accepted DELETE, not
-- device/reservation/release evidence. The protected operation fields and
-- exact observation semantics are still checked by the Go repository.
GRANT SELECT (observation_id,tenant_id,compute_operation_id),
    INSERT (observation_id,tenant_id,workload_id,compute_operation_id,provider_id,desired_generation,
    resource_kind,provider_resource_id,provider_resource_uid,provider_resource_version,result,
    operation_result,source,adapter_version,observed_at,source_timestamp,response_digest,details)
    ON public.compute_resource_observations TO ccp_delete_worker;
CREATE POLICY delete_worker_inspection_append ON public.compute_resource_observations FOR INSERT TO ccp_delete_worker
    WITH CHECK (tenant_id=public.compute_delete_worker_tenant() AND allocation_id IS NULL
        AND resource_kind='provider.operation' AND result='UNKNOWN' AND operation_result IS NOT NULL
        AND public.compute_delete_worker_accepted(tenant_id,compute_operation_id)
        AND EXISTS (SELECT 1 FROM public.compute_operations o JOIN public.compute_providers p ON p.provider_id=o.provider_id
            WHERE o.compute_operation_id=compute_resource_observations.compute_operation_id
              AND o.tenant_id=compute_resource_observations.tenant_id
              AND o.operation_kind='DELETE' AND o.desired_generation>1 AND o.allocation_id IS NULL
              AND o.compute_operation_id NOT LIKE 'pd-operation-%' AND o.status='RECONCILING'
              AND p.adapter_source=compute_resource_observations.source
              AND p.adapter_version=compute_resource_observations.adapter_version));

CREATE POLICY delete_worker_reconciled_append ON public.compute_outbox_events FOR INSERT TO ccp_delete_worker
    WITH CHECK (tenant_id=public.compute_delete_worker_tenant() AND producer='compute-control-panel'
        AND event_type='compute.operation.reconciled.v1' AND aggregate_type='compute_operation'
        AND schema_version=1 AND aggregate_version>1 AND delivery_state='PENDING'
        AND payload->>'operation_id'=aggregate_id AND payload->>'observation_id'=causation_id
        AND public.compute_delete_worker_accepted(tenant_id,aggregate_id)
        AND EXISTS (SELECT 1 FROM public.compute_operations o
            JOIN public.compute_resource_observations i ON i.tenant_id=o.tenant_id AND i.compute_operation_id=o.compute_operation_id
            WHERE o.tenant_id=compute_outbox_events.tenant_id AND o.compute_operation_id=compute_outbox_events.aggregate_id
              AND o.operation_kind='DELETE' AND o.desired_generation>1 AND o.allocation_id IS NULL
              AND o.compute_operation_id NOT LIKE 'pd-operation-%' AND i.observation_id=compute_outbox_events.causation_id
              AND o.version::text=compute_outbox_events.payload->>'operation_version'
              AND o.status=compute_outbox_events.payload->>'status'
              AND o.workload_id=compute_outbox_events.payload->>'workload_id'
              AND o.desired_generation::text=compute_outbox_events.payload->>'desired_generation'
              AND o.cleanup_required::text=compute_outbox_events.payload->>'cleanup_required'
              AND o.reconcile_required::text=compute_outbox_events.payload->>'reconcile_required'));
