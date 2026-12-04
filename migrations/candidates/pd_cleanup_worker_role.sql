-- Candidate only, PostgreSQL 16+, applied in one transaction by an independent
-- DBA after delete_worker_role.sql. Never part of the default migration chain.
-- Each runtime LOGIN has only ccp_pd_cleanup_worker membership
-- (INHERIT TRUE, SET FALSE, ADMIN FALSE) and a DBA-owned exact scope mapping.
DO $preflight$
DECLARE
  worker_oid oid;
  t text;
  acl_qual text;
  acl_check text;
BEGIN
  IF NOT (SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname=current_user) THEN
    RAISE EXCEPTION 'PD cleanup candidate requires independent DBA';
  END IF;
  SELECT oid INTO worker_oid FROM pg_catalog.pg_roles
    WHERE rolname='ccp_pd_cleanup_worker' AND NOT rolcanlogin AND NOT rolsuper
      AND NOT rolinherit AND NOT rolcreatedb AND NOT rolcreaterole
      AND NOT rolreplication AND NOT rolbypassrls;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'restricted NOLOGIN ccp_pd_cleanup_worker must be independently provisioned';
  END IF;
  IF EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members WHERE member=worker_oid)
     OR EXISTS (SELECT 1 FROM pg_catalog.pg_database WHERE datdba=worker_oid)
     OR EXISTS (SELECT 1 FROM pg_catalog.pg_namespace WHERE nspowner=worker_oid)
     OR EXISTS (SELECT 1 FROM pg_catalog.pg_class WHERE relowner=worker_oid)
     OR EXISTS (SELECT 1 FROM pg_catalog.pg_proc WHERE proowner=worker_oid)
     OR pg_catalog.has_database_privilege(worker_oid,pg_catalog.current_database(),'CREATE')
     OR pg_catalog.has_schema_privilege(worker_oid,'public','CREATE')
     OR EXISTS (SELECT 1 FROM pg_catalog.pg_class c CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) a WHERE a.grantee=worker_oid)
     OR EXISTS (SELECT 1 FROM pg_catalog.pg_attribute c CROSS JOIN LATERAL pg_catalog.aclexplode(c.attacl) a WHERE a.grantee=worker_oid)
  THEN RAISE EXCEPTION 'PD cleanup worker group has unexpected privileges'; END IF;

  -- Preserve the existing ordinary DELETE policies and non-worker ACLs.
  -- Tighten only the existing PUBLIC ACL fallback, ANDing the new exclusion
  -- to its original expression; never replace ordinary role policies.
  FOREACH t IN ARRAY ARRAY['compute_operations','compute_workloads','compute_allocations',
      'compute_outbox_events','compute_resource_observations','compute_providers'] LOOP
    SELECT pg_catalog.pg_get_expr(p.polqual,p.polrelid),pg_catalog.pg_get_expr(p.polwithcheck,p.polrelid)
      INTO acl_qual,acl_check
      FROM pg_catalog.pg_policy p JOIN pg_catalog.pg_class c ON c.oid=p.polrelid
      WHERE c.oid=pg_catalog.to_regclass('public.'||t) AND c.relrowsecurity
        AND p.polname='delete_worker_existing_acl' AND p.polcmd='*'
        AND p.polpermissive AND p.polroles=ARRAY[0::oid];
    IF NOT FOUND OR acl_qual IS NULL OR acl_check IS NULL
       OR pg_catalog.strpos(acl_qual,'ccp_delete_worker')=0
       OR pg_catalog.strpos(acl_check,'ccp_delete_worker')=0
       OR EXISTS (SELECT 1 FROM pg_catalog.pg_policy p
           WHERE p.polrelid=pg_catalog.to_regclass('public.'||t)
           AND 0::oid=ANY(p.polroles) AND p.polname<>'delete_worker_existing_acl')
    THEN RAISE EXCEPTION 'PD cleanup candidate requires ordinary DELETE ACL baseline: %',t; END IF;
    EXECUTE format('ALTER POLICY delete_worker_existing_acl ON public.%I
      USING ((%s) AND NOT pg_catalog.pg_has_role(session_user,''ccp_pd_cleanup_worker'',''MEMBER''))
      WITH CHECK ((%s) AND NOT pg_catalog.pg_has_role(session_user,''ccp_pd_cleanup_worker'',''MEMBER''))',
      t,acl_qual,acl_check);
  END LOOP;

  -- New protected relations have no prior RLS. Non-PD roles keep exactly
  -- their existing ACL behavior (including the independent binding login).
  FOREACH t IN ARRAY ARRAY['compute_pd_intents','compute_pd_promotions','compute_pd_intent_fences','kueue_job_create_pins'] LOOP
    IF EXISTS (SELECT 1 FROM pg_catalog.pg_class WHERE oid=pg_catalog.to_regclass('public.'||t) AND relrowsecurity)
        OR EXISTS (SELECT 1 FROM pg_catalog.pg_policy WHERE polrelid=pg_catalog.to_regclass('public.'||t))
    THEN RAISE EXCEPTION 'PD cleanup candidate requires pristine RLS: %',t; END IF;
    EXECUTE format('ALTER TABLE public.%I ENABLE ROW LEVEL SECURITY',t);
    EXECUTE format('CREATE POLICY pd_cleanup_existing_acl ON public.%I FOR ALL TO PUBLIC
      USING (NOT pg_catalog.pg_has_role(session_user,''ccp_pd_cleanup_worker'',''MEMBER''))
      WITH CHECK (NOT pg_catalog.pg_has_role(session_user,''ccp_pd_cleanup_worker'',''MEMBER''))',t);
  END LOOP;
END;
$preflight$;

CREATE TABLE public.compute_pd_cleanup_worker_bindings (
  login_role oid PRIMARY KEY,
  login_name name NOT NULL UNIQUE,
  tenant_id text NOT NULL,
  project_id text NOT NULL,
  owner_service text NOT NULL,
  owner_resource_type text NOT NULL,
  owner_resource_id text NOT NULL,
  provider_id text NOT NULL,
  pool_id text NOT NULL,
  target_resource_id text NOT NULL
    CHECK (target_resource_id ~ '^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?/[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$'),
  CHECK (tenant_id<>'' AND project_id<>'' AND owner_service<>'' AND owner_resource_type<>''
    AND owner_resource_id<>'' AND provider_id<>'' AND pool_id<>'')
);
REVOKE ALL ON public.compute_pd_cleanup_worker_bindings FROM PUBLIC, ccp_pd_cleanup_worker;
GRANT USAGE ON SCHEMA public TO ccp_pd_cleanup_worker;

-- Only the original DB login, with matching OID AND name, selects its binding.
-- No GUC, request body or SET ROLE can select another owner.
CREATE FUNCTION public.compute_pd_cleanup_worker_binding()
RETURNS TABLE(tenant_id text,project_id text,owner_service text,owner_resource_type text,
  owner_resource_id text,provider_id text,pool_id text,target_resource_id text)
LANGUAGE sql STABLE SECURITY DEFINER
ROWS 1 COST 10 SET search_path=pg_catalog,pg_temp SET jit=off
AS $binding$
  SELECT b.tenant_id,b.project_id,b.owner_service,b.owner_resource_type,b.owner_resource_id,
    b.provider_id,b.pool_id,b.target_resource_id
  FROM public.compute_pd_cleanup_worker_bindings b
  WHERE b.login_role=session_user::text::regrole::oid AND b.login_name=session_user
    AND pg_catalog.pg_has_role(session_user,'ccp_pd_cleanup_worker','USAGE')
$binding$;
REVOKE ALL ON FUNCTION public.compute_pd_cleanup_worker_binding() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.compute_pd_cleanup_worker_binding() TO ccp_pd_cleanup_worker;

-- RLS needs the immutable accepted identity for all related tables. DEFINER
-- avoids recursive RLS joins and exposes only the caller's exact accepted
-- identity; no current revocation check here, because inspect-only recovery
-- must survive restoration of authority. The Go effect fence still locks
-- the current source independently. No acceptance or authority is created.
CREATE FUNCTION public.compute_pd_cleanup_worker_scope()
RETURNS TABLE(tenant_id text,workload_id text,intent_id text,allocation_id text,
  create_id text,cleanup_id text,intent_event text,workload_event text,create_event text,cleanup_event text,
  provider_id text,desired_generation bigint,target_id text,target_uid text)
LANGUAGE sql STABLE SECURITY DEFINER
ROWS 1 COST 10 SET search_path=pg_catalog,pg_temp SET jit=off
AS $scope$
  SELECT i.tenant_id,i.workload_id,i.intent_id,p.allocation_id,c.compute_operation_id,d.compute_operation_id,
    i.event_id,p.workload_event_id,p.operation_event_id,e.event_id,p.provider_id,p.target_generation,
    d.target_resource_id,d.target_resource_uid
  -- The binding names one unique (namespace,job_name) CREATE pin. Anchor
  -- the scope at that indexed identity, rather than scanning a tenant's
  -- historical intents. Consequently at most one scope row can be returned.
  FROM public.compute_pd_cleanup_worker_binding() b
  JOIN public.kueue_job_create_pins k ON k.tenant_id=b.tenant_id
    AND k.namespace=pg_catalog.split_part(b.target_resource_id,'/',1)
    AND k.job_name=pg_catalog.split_part(b.target_resource_id,'/',2)
    AND k.operation_kind='CREATE' AND k.target_resource_id='' AND k.target_resource_uid=''
  JOIN public.compute_operations c ON c.compute_operation_id=k.operation_id AND c.tenant_id=b.tenant_id
    AND c.workload_id=k.workload_id AND c.provider_id=b.provider_id AND c.provider_id=k.provider_id
    AND c.desired_generation=k.desired_generation AND c.operation_kind='CREATE' AND c.status='SUCCEEDED'
    AND c.provider_resource_id=b.target_resource_id AND c.provider_resource_uid=k.job_uid
    AND c.provider_request_digest=k.request_digest AND c.idempotency_key=k.idempotency_key
  JOIN public.compute_pd_promotions p ON p.operation_id=c.compute_operation_id AND p.tenant_id=b.tenant_id
    AND p.workload_id=c.workload_id AND p.project_id=b.project_id AND p.provider_id=b.provider_id
    AND p.pool_id=b.pool_id AND p.target_generation=c.desired_generation AND p.allocation_id=c.allocation_id
  JOIN public.compute_pd_intents i ON i.intent_id=p.intent_id AND i.tenant_id=b.tenant_id
    AND i.project_id=b.project_id AND i.workload_id=p.workload_id AND i.provider_id=b.provider_id
    AND i.owner_service=b.owner_service AND i.owner_resource_type=b.owner_resource_type
    AND i.owner_resource_id=b.owner_resource_id AND i.target_generation=p.target_generation
    AND c.idempotency_key='pd-create-'||i.intent_id AND c.provider_request_digest='sha256:'||i.intent_id
  JOIN public.compute_workloads w ON w.tenant_id=i.tenant_id AND w.workload_id=i.workload_id
    AND w.project_id=i.project_id AND w.owner_service=i.owner_service
    AND w.owner_resource_type=i.owner_resource_type AND w.owner_resource_id=i.owner_resource_id
  JOIN public.compute_operations d ON d.compute_operation_id='pd-operation-cleanup-'||i.intent_id
    AND d.tenant_id=i.tenant_id AND d.workload_id=i.workload_id AND d.allocation_id=p.allocation_id
    AND d.provider_id=p.provider_id AND d.desired_generation=p.target_generation AND d.operation_kind='DELETE'
    AND d.idempotency_key='pd-delete-'||i.intent_id AND d.provider_request_digest=c.provider_request_digest
    AND d.target_resource_id=c.provider_resource_id AND d.target_resource_uid=c.provider_resource_uid
  JOIN public.compute_outbox_events e ON e.event_id='pd-cleanup-event-'||i.intent_id
    AND e.tenant_id=i.tenant_id AND e.producer='compute-control-panel' AND e.aggregate_type='compute_operation'
    AND e.aggregate_id=d.compute_operation_id AND e.event_type='compute.pd.operation.cleanup_requested.v1'
    AND e.aggregate_version=1 AND e.schema_version=1 AND e.causation_id=p.operation_event_id
    AND e.payload=pg_catalog.jsonb_build_object('intent_id',i.intent_id,'create_operation_id',c.compute_operation_id,
      'operation_id',d.compute_operation_id,'allocation_id',p.allocation_id,'workload_id',i.workload_id,
      'provider_id',p.provider_id,'desired_generation',p.target_generation,'operation_kind','DELETE',
      'request_digest',d.provider_request_digest,'target_resource_id',d.target_resource_id,'target_resource_uid',d.target_resource_uid)
$scope$;
REVOKE ALL ON FUNCTION public.compute_pd_cleanup_worker_scope() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.compute_pd_cleanup_worker_scope() TO ccp_pd_cleanup_worker;

GRANT SELECT (intent_id,workload_id,tenant_id,project_id,owner_service,owner_resource_type,owner_resource_id,
  provider_id,target_generation,candidate,fence_version,valid_until,recorded_at,event_id)
  ON public.compute_pd_intents TO ccp_pd_cleanup_worker;
GRANT SELECT (intent_id,workload_id,tenant_id,project_id,target_generation,provider_id,pool_id,
  allocation_id,operation_id,workload_event_id,operation_event_id)
  ON public.compute_pd_promotions TO ccp_pd_cleanup_worker;
CREATE POLICY pd_cleanup_intent_read ON public.compute_pd_intents FOR SELECT TO ccp_pd_cleanup_worker
  USING (EXISTS (SELECT 1 FROM public.compute_pd_cleanup_worker_scope() s
    WHERE s.tenant_id=compute_pd_intents.tenant_id AND s.intent_id=compute_pd_intents.intent_id));
CREATE POLICY pd_cleanup_promotion_read ON public.compute_pd_promotions FOR SELECT TO ccp_pd_cleanup_worker
  USING (EXISTS (SELECT 1 FROM public.compute_pd_cleanup_worker_scope() s
    WHERE s.tenant_id=compute_pd_promotions.tenant_id AND s.intent_id=compute_pd_promotions.intent_id));

-- FOR SHARE / FOR UPDATE require a column UPDATE privilege and visible
-- UPDATE policy even for read locks. WITH CHECK(false) rejects all actual
-- writes, including no-op edits. The fence has no updated_at column.
GRANT SELECT (workload_id,tenant_id,project_id,owner_service,owner_resource_type,owner_resource_id,
  desired_generation,desired_state,latest_allocation_id), UPDATE (updated_at)
  ON public.compute_workloads TO ccp_pd_cleanup_worker;
GRANT SELECT (allocation_id,tenant_id,workload_id,provider_id,desired_generation,phase), UPDATE (updated_at)
  ON public.compute_allocations TO ccp_pd_cleanup_worker;
GRANT SELECT (workload_id,tenant_id,project_id,provider_id,target_generation,candidate,fence_version,revoked),
  UPDATE (fence_version) ON public.compute_pd_intent_fences TO ccp_pd_cleanup_worker;
CREATE POLICY pd_cleanup_workload_read ON public.compute_workloads FOR SELECT TO ccp_pd_cleanup_worker
  USING (EXISTS (SELECT 1 FROM public.compute_pd_cleanup_worker_scope() s
    WHERE s.tenant_id=compute_workloads.tenant_id AND s.workload_id=compute_workloads.workload_id));
CREATE POLICY pd_cleanup_workload_lock ON public.compute_workloads FOR UPDATE TO ccp_pd_cleanup_worker
  USING (EXISTS (SELECT 1 FROM public.compute_pd_cleanup_worker_scope() s
    WHERE s.tenant_id=compute_workloads.tenant_id AND s.workload_id=compute_workloads.workload_id)) WITH CHECK (false);
CREATE POLICY pd_cleanup_allocation_read ON public.compute_allocations FOR SELECT TO ccp_pd_cleanup_worker
  USING (EXISTS (SELECT 1 FROM public.compute_pd_cleanup_worker_scope() s
    WHERE s.tenant_id=compute_allocations.tenant_id AND s.allocation_id=compute_allocations.allocation_id));
CREATE POLICY pd_cleanup_allocation_lock ON public.compute_allocations FOR UPDATE TO ccp_pd_cleanup_worker
  USING (EXISTS (SELECT 1 FROM public.compute_pd_cleanup_worker_scope() s
    WHERE s.tenant_id=compute_allocations.tenant_id AND s.allocation_id=compute_allocations.allocation_id)) WITH CHECK (false);
CREATE POLICY pd_cleanup_fence_read ON public.compute_pd_intent_fences FOR SELECT TO ccp_pd_cleanup_worker
  USING (EXISTS (SELECT 1 FROM public.compute_pd_cleanup_worker_scope() s
    WHERE s.tenant_id=compute_pd_intent_fences.tenant_id AND s.workload_id=compute_pd_intent_fences.workload_id
    AND s.desired_generation=compute_pd_intent_fences.target_generation
    AND s.intent_id=compute_pd_intent_fences.candidate->>'IntentID'));
CREATE POLICY pd_cleanup_fence_lock ON public.compute_pd_intent_fences FOR UPDATE TO ccp_pd_cleanup_worker
  USING (EXISTS (SELECT 1 FROM public.compute_pd_cleanup_worker_scope() s
    WHERE s.tenant_id=compute_pd_intent_fences.tenant_id AND s.workload_id=compute_pd_intent_fences.workload_id
    AND s.desired_generation=compute_pd_intent_fences.target_generation
    AND s.intent_id=compute_pd_intent_fences.candidate->>'IntentID')) WITH CHECK (false);

GRANT SELECT (namespace,job_name,job_uid,tenant_id,operation_id,workload_id,provider_id,
  desired_generation,request_digest,idempotency_key,operation_kind,target_resource_id,target_resource_uid)
  ON public.kueue_job_create_pins TO ccp_pd_cleanup_worker;
CREATE POLICY pd_cleanup_pin_read ON public.kueue_job_create_pins FOR SELECT TO ccp_pd_cleanup_worker
  USING (EXISTS (SELECT 1 FROM public.compute_pd_cleanup_worker_scope() s
    WHERE s.tenant_id=kueue_job_create_pins.tenant_id AND s.create_id=kueue_job_create_pins.operation_id
      AND s.target_id=kueue_job_create_pins.namespace||'/'||kueue_job_create_pins.job_name
      AND s.target_uid=kueue_job_create_pins.job_uid));

GRANT SELECT (compute_operation_id,tenant_id,workload_id,allocation_id,provider_id,idempotency_key,
  provider_request_digest,desired_generation,version,fence_token,operation_kind,status,lease_owner,
  lease_expires_at,target_resource_id,target_resource_uid,provider_resource_id,provider_resource_uid,
  error_code,manual_review_code,cleanup_required,reconcile_required,updated_at),
  UPDATE (version,fence_token,status,lease_owner,lease_expires_at,provider_resource_id,provider_resource_uid,
  error_code,manual_review_code,cleanup_required,reconcile_required,updated_at)
  ON public.compute_operations TO ccp_pd_cleanup_worker;
CREATE POLICY pd_cleanup_operation_read ON public.compute_operations FOR SELECT TO ccp_pd_cleanup_worker
  USING (EXISTS (SELECT 1 FROM public.compute_pd_cleanup_worker_scope() s
    WHERE s.tenant_id=compute_operations.tenant_id AND compute_operations.compute_operation_id IN (s.create_id,s.cleanup_id)));
-- CREATE is lock-only. Only nonterminal, accepted compensating DELETE is
-- mutable; immutable request columns have no UPDATE grant. The trusted Go
-- journal still enforces lease CAS and authoritative observation semantics.
CREATE POLICY pd_cleanup_operation_update ON public.compute_operations FOR UPDATE TO ccp_pd_cleanup_worker
  USING (EXISTS (SELECT 1 FROM public.compute_pd_cleanup_worker_scope() s
    WHERE s.tenant_id=compute_operations.tenant_id AND (compute_operations.compute_operation_id=s.create_id
      OR (compute_operations.compute_operation_id=s.cleanup_id
          AND compute_operations.status IN ('PENDING','LEASED','IN_FLIGHT','UNKNOWN','RECONCILING')))))
  WITH CHECK (operation_kind='DELETE' AND status IN ('PENDING','LEASED','IN_FLIGHT','UNKNOWN','RECONCILING',
    'SUCCEEDED','MANUAL_REVIEW','SUPERSEDED')
    AND EXISTS (SELECT 1 FROM public.compute_pd_cleanup_worker_scope() s
      WHERE s.tenant_id=compute_operations.tenant_id AND s.cleanup_id=compute_operations.compute_operation_id));

GRANT SELECT (event_id,producer,event_type,schema_version,tenant_id,aggregate_type,aggregate_id,
  aggregate_version,causation_id,payload),
  INSERT (event_id,producer,event_type,schema_version,tenant_id,aggregate_type,aggregate_id,
  aggregate_version,occurred_at,correlation_id,causation_id,payload,delivery_state)
  ON public.compute_outbox_events TO ccp_pd_cleanup_worker;
CREATE POLICY pd_cleanup_outbox_read ON public.compute_outbox_events FOR SELECT TO ccp_pd_cleanup_worker
  USING (EXISTS (SELECT 1 FROM public.compute_pd_cleanup_worker_scope() s
    WHERE s.tenant_id=compute_outbox_events.tenant_id AND
      (compute_outbox_events.event_id IN (s.intent_event,s.workload_event,s.create_event,s.cleanup_event)
       OR (compute_outbox_events.producer='compute-control-panel' AND compute_outbox_events.aggregate_type='compute_operation'
           AND compute_outbox_events.aggregate_id=s.cleanup_id AND compute_outbox_events.event_type='compute.operation.reconciled.v1'))));

GRANT SELECT (observation_id,tenant_id,compute_operation_id),
  INSERT (observation_id,tenant_id,workload_id,compute_operation_id,provider_id,desired_generation,
  resource_kind,provider_resource_id,provider_resource_uid,provider_resource_version,result,
  operation_result,source,adapter_version,observed_at,source_timestamp,response_digest,details)
  ON public.compute_resource_observations TO ccp_pd_cleanup_worker;
CREATE POLICY pd_cleanup_inspection_read ON public.compute_resource_observations FOR SELECT TO ccp_pd_cleanup_worker
  USING (EXISTS (SELECT 1 FROM public.compute_pd_cleanup_worker_scope() s
    WHERE s.tenant_id=compute_resource_observations.tenant_id AND s.cleanup_id=compute_resource_observations.compute_operation_id));
CREATE POLICY pd_cleanup_inspection_append ON public.compute_resource_observations FOR INSERT TO ccp_pd_cleanup_worker
  WITH CHECK (allocation_id IS NULL AND resource_kind='provider.operation' AND result='UNKNOWN'
    AND provider_resource_id IS NULL AND provider_resource_uid IS NULL
    AND operation_result IN ('TARGET_ABSENT','OPERATION_IN_PROGRESS','CONFLICT')
    AND source='kubernetes-jobset' AND adapter_version='pd-jobset-v1alpha2'
    AND EXISTS (SELECT 1 FROM public.compute_pd_cleanup_worker_scope() s
      JOIN public.compute_operations o ON o.tenant_id=s.tenant_id AND o.compute_operation_id=s.cleanup_id
      WHERE s.tenant_id=compute_resource_observations.tenant_id AND s.cleanup_id=compute_resource_observations.compute_operation_id
      AND s.workload_id=compute_resource_observations.workload_id AND s.provider_id=compute_resource_observations.provider_id
      AND s.desired_generation=compute_resource_observations.desired_generation AND o.status='RECONCILING'));
CREATE POLICY pd_cleanup_reconciled_append ON public.compute_outbox_events FOR INSERT TO ccp_pd_cleanup_worker
  WITH CHECK (producer='compute-control-panel' AND event_type='compute.operation.reconciled.v1'
    AND aggregate_type='compute_operation' AND schema_version=1 AND aggregate_version>1 AND delivery_state='PENDING'
    AND payload->>'operation_id'=aggregate_id AND payload->>'observation_id'=causation_id
    AND EXISTS (SELECT 1 FROM public.compute_pd_cleanup_worker_scope() s
      JOIN public.compute_operations o ON o.tenant_id=s.tenant_id AND o.compute_operation_id=s.cleanup_id
      JOIN public.compute_resource_observations i ON i.tenant_id=o.tenant_id AND i.compute_operation_id=o.compute_operation_id
      WHERE s.tenant_id=compute_outbox_events.tenant_id AND s.cleanup_id=compute_outbox_events.aggregate_id
      AND i.observation_id=compute_outbox_events.causation_id
      AND o.version::text=compute_outbox_events.payload->>'operation_version'
      AND o.status=compute_outbox_events.payload->>'status'
      AND o.workload_id=compute_outbox_events.payload->>'workload_id'
      AND o.desired_generation::text=compute_outbox_events.payload->>'desired_generation'
      AND o.cleanup_required::text=compute_outbox_events.payload->>'cleanup_required'
      AND o.reconcile_required::text=compute_outbox_events.payload->>'reconcile_required'));
