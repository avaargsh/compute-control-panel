-- Disposable CI only. Do not apply candidate DDL to a deployed database.
\set ON_ERROR_STOP on
BEGIN;
\ir ../candidates/versioned_compute_resources.sql

DO $test$
DECLARE
    digest TEXT := 'sha256:' || repeat('a',64);
    accelerator_spec JSONB := '{"schema_version":1,"vendor":"fixture","model":"gpu-a","capabilities":{}}';
    pool_spec JSONB := '{"schema_version":1,"provider_refs":[],"accelerator_refs":[{"accelerator_id":"gpu-a","revision":1}]}';
    project_spec JSONB := '{"schema_version":1,"pool_refs":[{"pool_id":"pool-a","revision":1}]}';
BEGIN
    -- CHECK must reject NULL from absent JSON keys, not only FALSE.
    BEGIN
        INSERT INTO public.compute_pool_revisions(tenant_id,pool_id,revision,spec,spec_digest,created_by)
        VALUES('tenant-a','invalid',1,'{"schema_version":1}',digest,'fixture');
        RAISE EXCEPTION 'missing JSON keys accepted';
    EXCEPTION WHEN check_violation THEN NULL;
    END;

    INSERT INTO public.compute_accelerator_revisions(tenant_id,accelerator_id,revision,spec,spec_digest,created_by)
    VALUES('tenant-a','gpu-a',1,accelerator_spec,digest,'fixture'),
          ('tenant-a','gpu-b',1,accelerator_spec,digest,'fixture'),
          ('tenant-b','gpu-a',1,accelerator_spec,digest,'fixture');
    INSERT INTO public.compute_accelerators(tenant_id,accelerator_id,state,current_revision,version,created_by,updated_by,last_action,last_reason_code)
    VALUES('tenant-a','gpu-a','DRAFT',1,1,'fixture','fixture','CREATED','CREATED'),
          ('tenant-a','gpu-b','DRAFT',1,1,'fixture','fixture','CREATED','CREATED'),
          ('tenant-b','gpu-a','DRAFT',1,1,'fixture','fixture','CREATED','CREATED');
    UPDATE public.compute_accelerators SET state='ACTIVE',version=2,last_action='STATE_TRANSITIONED',last_reason_code='ACTIVATED'
    WHERE tenant_id='tenant-a' AND accelerator_id='gpu-a';

    INSERT INTO public.compute_pool_revisions(tenant_id,pool_id,revision,spec,spec_digest,created_by)
    VALUES('tenant-a','pool-a',1,pool_spec,digest,'fixture');
    INSERT INTO public.compute_pool_accelerator_revision_refs(tenant_id,pool_id,pool_revision,accelerator_id,accelerator_revision)
    VALUES('tenant-a','pool-a',1,'gpu-a',1);
    INSERT INTO public.compute_pools(tenant_id,pool_id,state,current_revision,version,created_by,updated_by,last_action,last_reason_code)
    VALUES('tenant-a','pool-a','DRAFT',1,1,'fixture','fixture','CREATED','CREATED');
    UPDATE public.compute_pools SET state='ACTIVE',version=2,last_action='STATE_TRANSITIONED',last_reason_code='ACTIVATED'
    WHERE tenant_id='tenant-a' AND pool_id='pool-a';

    INSERT INTO public.compute_project_revisions(tenant_id,project_id,revision,spec,spec_digest,created_by)
    VALUES('tenant-a','project-a',1,project_spec,digest,'fixture');
    INSERT INTO public.compute_project_pool_revision_refs(tenant_id,project_id,project_revision,pool_id,pool_revision)
    VALUES('tenant-a','project-a',1,'pool-a',1);
    INSERT INTO public.compute_projects(tenant_id,project_id,state,current_revision,version,created_by,updated_by,last_action,last_reason_code)
    VALUES('tenant-a','project-a','ACTIVE',1,1,'fixture','fixture','CREATED','CREATED');
    IF NOT EXISTS (SELECT 1 FROM public.compute_project_revisions WHERE tenant_id='tenant-a' AND project_id='project-a' AND sealed)
       OR NOT EXISTS (SELECT 1 FROM public.compute_pool_revisions WHERE tenant_id='tenant-a' AND pool_id='pool-a' AND sealed) THEN
        RAISE EXCEPTION 'published revisions not sealed';
    END IF;

    BEGIN
        INSERT INTO public.compute_pool_accelerator_revision_refs(tenant_id,pool_id,pool_revision,accelerator_id,accelerator_revision)
        VALUES('tenant-a','pool-a',1,'gpu-b',1);
        RAISE EXCEPTION 'late edge insert accepted';
    EXCEPTION WHEN object_not_in_prerequisite_state THEN NULL;
    END;
    BEGIN
        UPDATE public.compute_pool_revisions SET sealed=FALSE WHERE tenant_id='tenant-a' AND pool_id='pool-a';
        RAISE EXCEPTION 'revision unseal accepted';
    EXCEPTION WHEN object_not_in_prerequisite_state THEN NULL;
    END;
    BEGIN
        TRUNCATE public.compute_pool_accelerator_revision_refs;
        RAISE EXCEPTION 'edge truncate accepted';
    EXCEPTION WHEN object_not_in_prerequisite_state THEN NULL;
    END;
    BEGIN
        DELETE FROM public.compute_pools WHERE tenant_id='tenant-a' AND pool_id='pool-a';
        RAISE EXCEPTION 'aggregate delete accepted';
    EXCEPTION WHEN object_not_in_prerequisite_state THEN NULL;
    END;
    -- A foreign-only revision cannot be referenced even before sealing.
    INSERT INTO public.compute_pool_revisions(tenant_id,pool_id,revision,spec,spec_digest,created_by)
    VALUES('tenant-a','pool-a',2,pool_spec,digest,'fixture');
    BEGIN
        INSERT INTO public.compute_pool_accelerator_revision_refs(tenant_id,pool_id,pool_revision,accelerator_id,accelerator_revision)
        VALUES('tenant-a','pool-a',2,'gpu-a',2);
        RAISE EXCEPTION 'missing target revision accepted';
    EXCEPTION WHEN foreign_key_violation THEN NULL;
    END;
    -- Declared edges and normalized edges must agree before publication.
    BEGIN
        UPDATE public.compute_pools SET current_revision=2,version=3,last_action='REVISION_PUBLISHED',last_reason_code='PUBLISHED'
        WHERE tenant_id='tenant-a' AND pool_id='pool-a';
        RAISE EXCEPTION 'incomplete graph published';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
    INSERT INTO public.compute_pool_accelerator_revision_refs(tenant_id,pool_id,pool_revision,accelerator_id,accelerator_revision)
    VALUES('tenant-a','pool-a',2,'gpu-a',1);
    UPDATE public.compute_pools SET current_revision=2,version=3,last_action='REVISION_PUBLISHED',last_reason_code='PUBLISHED'
    WHERE tenant_id='tenant-a' AND pool_id='pool-a';
    IF NOT EXISTS (SELECT 1 FROM public.compute_pool_revisions WHERE tenant_id='tenant-a' AND pool_id='pool-a' AND revision=2 AND sealed)
       OR NOT EXISTS (SELECT 1 FROM public.compute_project_pool_revision_refs WHERE tenant_id='tenant-a' AND project_id='project-a' AND pool_revision=1)
       OR (SELECT count(*) FROM public.compute_resource_lifecycle_audit WHERE tenant_id='tenant-a' AND resource_kind='COMPUTE_POOL' AND resource_id='pool-a') <> 3 THEN
        RAISE EXCEPTION 'versioned graph or audit not preserved';
    END IF;
    SET CONSTRAINTS ALL IMMEDIATE;
END;
$test$;
-- The existing fixture advances Pool to revision 2 while Project stays at 1.
-- No grant may silently follow a new revision. Publish a matching Project.
\ir ../candidates/compute_pool_read_grants.sql
INSERT INTO public.compute_project_revisions(tenant_id,project_id,revision,spec,spec_digest,created_by)
VALUES('tenant-a','project-a',2,'{"schema_version":1,"pool_refs":[{"pool_id":"pool-a","revision":2}]}','sha256:'||repeat('a',64),'fixture');
INSERT INTO public.compute_project_pool_revision_refs(tenant_id,project_id,project_revision,pool_id,pool_revision)
VALUES('tenant-a','project-a',2,'pool-a',2);
UPDATE public.compute_projects SET current_revision=2,version=2,last_action='REVISION_PUBLISHED',last_reason_code='PUBLISHED'
WHERE tenant_id='tenant-a' AND project_id='project-a';
INSERT INTO public.compute_providers(provider_id,cluster_scope,adapter_source,adapter_version,capability_digest)
VALUES('pool-grant-fixture','scope-a','kubernetes','v1','sha256:'||repeat('a',64));
INSERT INTO public.compute_service_identities(spiffe_id,tenant_id,service_name,not_before)
VALUES('spiffe://fixture/pool-reader','tenant-a','pool-reader',clock_timestamp()-interval '1 minute');
INSERT INTO public.compute_service_project_grants(spiffe_id,tenant_id,project_id,granted_by,not_before)
VALUES('spiffe://fixture/pool-reader','tenant-a','project-a','fixture',clock_timestamp()-interval '1 minute');
INSERT INTO public.compute_pool_provider_revision_routes(tenant_id,pool_id,pool_revision,provider_id,cluster_scope,cluster_uid,topology_revision)
VALUES('tenant-a','pool-a',2,'pool-grant-fixture','scope-a','uid-a',1);

-- A service-side caller gets no row merely because it has a Project grant.
SET LOCAL ROLE ccp_pool_grant_reader;
DO $test$
BEGIN
    IF EXISTS (SELECT 1 FROM public.compute_pool_read_authority('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','uid-a','model-a','gpu-a','shape-a','fabric-a')) THEN
        RAISE EXCEPTION 'project grant escalated to pool permission';
    END IF;
    BEGIN
        PERFORM 1 FROM public.compute_pool_read_grants;
        RAISE EXCEPTION 'reader accessed raw grant rows';
    EXCEPTION WHEN insufficient_privilege THEN NULL;
    END;
END;
$test$;
RESET ROLE;
INSERT INTO public.compute_pool_read_grants(grant_id,subject,tenant_id,project_id,project_revision,pool_id,pool_revision,provider_id,model_id,gpu_id,shape_id,fabric_id,not_before,expires_at)
VALUES('grant-a','spiffe://fixture/pool-reader','tenant-a','project-a',2,'pool-a',2,'pool-grant-fixture','model-a','gpu-a','shape-a','fabric-a',clock_timestamp()-interval '1 minute',clock_timestamp()+interval '10 minutes');
SET LOCAL ROLE ccp_pool_grant_reader;
DO $test$
BEGIN
    IF (SELECT count(*) FROM public.compute_pool_read_authority('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','uid-a','model-a','gpu-a','shape-a','fabric-a') WHERE grant_id='grant-a' AND project_version=2 AND pool_revision=2 AND provider_version=1 AND expires_at>observed_at)<>1 THEN
        RAISE EXCEPTION 'exact grant lookup failed';
    END IF;
    IF EXISTS (SELECT 1 FROM public.compute_pool_read_authority('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','foreign-uid','model-a','gpu-a','shape-a','fabric-a'))
       OR EXISTS (SELECT 1 FROM public.compute_pool_read_authority('spiffe://fixture/pool-reader','tenant-b','project-a','pool-a','pool-grant-fixture','uid-a','model-a','gpu-a','shape-a','fabric-a'))
       OR EXISTS (SELECT 1 FROM public.compute_pool_read_authority('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','uid-a','foreign-model','gpu-a','shape-a','fabric-a')) THEN
        RAISE EXCEPTION 'scope escaped exact grant';
    END IF;
    BEGIN
        UPDATE public.compute_pool_read_grants SET revoked_at=clock_timestamp();
        RAISE EXCEPTION 'reader mutated grant';
    EXCEPTION WHEN insufficient_privilege THEN NULL;
    END;
END;
$test$;
RESET ROLE;
UPDATE public.compute_pool_read_grants SET revoked_at=clock_timestamp() WHERE grant_id='grant-a';
DO $test$
BEGIN
    BEGIN
        UPDATE public.compute_pool_read_grants SET revoked_at=NULL WHERE grant_id='grant-a';
        RAISE EXCEPTION 'grant resurrection accepted';
    EXCEPTION WHEN object_not_in_prerequisite_state THEN NULL;
    END;
END;
$test$;
SET LOCAL ROLE ccp_pool_grant_reader;
DO $test$
BEGIN
    IF EXISTS (SELECT 1 FROM public.compute_pool_read_authority('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','uid-a','model-a','gpu-a','shape-a','fabric-a')) THEN
        RAISE EXCEPTION 'revoked pool grant remained visible';
    END IF;
END;
$test$;
RESET ROLE;
ROLLBACK;
\echo versioned_pool_candidate=PASS postgres=real schema=rolled_back production_grant=false
\echo pool_grant_candidate=PASS postgres=real schema=rolled_back production_grant=false
