-- Disposable PostgreSQL 16+ only. The database must already have the
-- original numbered migrations. Candidate DDL and fixtures roll back.
\set ON_ERROR_STOP on
BEGIN;
\ir ../candidates/versioned_compute_resources.sql
\ir ../candidates/compute_pool_roles.sql
\ir ../candidates/compute_pool_read_grants.sql
\ir fixtures/versioned_pool_grant_seed.sql
\ir ../candidates/compute_quota_binding_roles.sql
\ir ../candidates/compute_quota_binding.sql

-- The normal inventory-read role must never gain the quota policy reader.
SET LOCAL ROLE ccp_pool_grant_reader;
DO $test$
BEGIN
    BEGIN
        PERFORM 1 FROM public.compute_quota_binding_route('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','batch');
        RAISE EXCEPTION 'inventory role could resolve quota binding';
    EXCEPTION WHEN insufficient_privilege THEN NULL;
    END;
END;
$test$;
RESET ROLE;
SET LOCAL ROLE ccp_quota_binding_reader;
DO $test$
BEGIN
    IF EXISTS (SELECT 1 FROM public.compute_quota_binding_route('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','batch')) THEN
        RAISE EXCEPTION 'project membership implicitly created a quota mapping';
    END IF;
    BEGIN
        PERFORM 1 FROM public.compute_quota_bindings;
        RAISE EXCEPTION 'reader can enumerate raw bindings';
    EXCEPTION WHEN insufficient_privilege THEN NULL;
    END;
    BEGIN
        PERFORM 1 FROM public.compute_pool_read_authority('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','uid-a','m','g','s','f');
        RAISE EXCEPTION 'quota reader obtained inventory authority';
    EXCEPTION WHEN insufficient_privilege THEN NULL;
    END;
END;
$test$;
RESET ROLE;
\ir fixtures/quota_binding_seed.sql

-- Valid policy exists, but its lookup is read-only and identity-scoped.
SET LOCAL ROLE ccp_quota_binding_reader;
DO $test$
BEGIN
    IF (SELECT count(*) FROM public.compute_quota_binding_route('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','batch')
        WHERE policy_revision=2 AND project_version=2 AND pool_revision=2 AND pool_version=3
          AND provider_version=1 AND topology_revision=1 AND cluster_scope='scope-a' AND cluster_uid='uid-a'
          AND cluster_namespace_uid='system-uid' AND namespace_name='tenant-a-ns' AND namespace_uid='ns-uid'
          AND local_queue_name='tenant-a-queue' AND local_queue_uid='lq-uid'
          AND cluster_queue_name='cluster-queue' AND cluster_queue_uid='cq-uid'
          AND flavor_name='gpu-flavor' AND flavor_uid='flavor-uid' AND expires_at>observed_at) <> 1 THEN
        RAISE EXCEPTION 'wrong or missing exact route';
    END IF;
    IF EXISTS (SELECT 1 FROM public.compute_quota_binding_route('spiffe://fixture/pool-reader','tenant-b','project-a','pool-a','pool-grant-fixture','batch'))
       OR EXISTS (SELECT 1 FROM public.compute_quota_binding_route('spiffe://fixture/foreign','tenant-a','project-a','pool-a','pool-grant-fixture','batch'))
       OR EXISTS (SELECT 1 FROM public.compute_quota_binding_route('spiffe://fixture/pool-reader','tenant-a','project-b','pool-a','pool-grant-fixture','batch'))
       OR EXISTS (SELECT 1 FROM public.compute_quota_binding_route('spiffe://fixture/pool-reader','tenant-a','project-a','pool-b','pool-grant-fixture','batch'))
       OR EXISTS (SELECT 1 FROM public.compute_quota_binding_route('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','foreign','batch'))
       OR EXISTS (SELECT 1 FROM public.compute_quota_binding_route('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','other'))
       OR EXISTS (SELECT 1 FROM public.compute_quota_binding_route('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','future'))
       OR EXISTS (SELECT 1 FROM public.compute_quota_binding_route('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','expired')) THEN
        RAISE EXCEPTION 'scope or effective time escaped';
    END IF;
    BEGIN
        UPDATE public.compute_quota_bindings SET expires_at=clock_timestamp()+interval '1 day';
        RAISE EXCEPTION 'reader mutated policy';
    EXCEPTION WHEN insufficient_privilege THEN NULL;
    END;
END;
$test$;
RESET ROLE;
DO $test$
BEGIN
    BEGIN
        UPDATE public.compute_quota_bindings SET local_queue_uid='replacement' WHERE workload_class='batch';
        RAISE EXCEPTION 'pin mutation accepted';
    EXCEPTION WHEN object_not_in_prerequisite_state THEN NULL;
    END;
    BEGIN
        DELETE FROM public.compute_quota_bindings WHERE workload_class='batch';
        RAISE EXCEPTION 'binding delete accepted';
    EXCEPTION WHEN object_not_in_prerequisite_state THEN NULL;
    END;
    BEGIN
        TRUNCATE public.compute_quota_bindings;
        RAISE EXCEPTION 'binding truncate accepted';
    EXCEPTION WHEN object_not_in_prerequisite_state THEN NULL;
    END;
END;
$test$;
-- A valid provider route at the wrong Pool revision is still not the
-- edge declared by this project. Reject at write time, not just read time.
INSERT INTO public.compute_pool_provider_revision_routes(tenant_id,pool_id,pool_revision,provider_id,cluster_scope,cluster_uid,topology_revision)
VALUES('tenant-a','pool-a',1,'pool-grant-fixture','scope-a','uid-a',1);
DO $test$ BEGIN
    BEGIN
        INSERT INTO public.compute_quota_bindings(tenant_id,project_id,project_revision,pool_id,pool_revision,provider_id,workload_class,cluster_namespace_uid,
          namespace_name,namespace_uid,local_queue_name,local_queue_uid,cluster_queue_name,cluster_queue_uid,flavor_name,flavor_uid,not_before,expires_at)
        VALUES('tenant-a','project-a',2,'pool-a',1,'pool-grant-fixture','wrong-revision','system-uid',
          'tenant-a-ns','ns-uid','tenant-a-queue','lq-uid','cluster-queue','cq-uid','gpu-flavor','flavor-uid',
          clock_timestamp()-interval '1 minute',clock_timestamp()+interval '1 minute');
        RAISE EXCEPTION 'mismatched project to pool revision accepted';
    EXCEPTION WHEN object_not_in_prerequisite_state THEN NULL;
    END;
END; $test$;

-- Each negative changes exactly one authority and rolls it back.
SAVEPOINT stale_project;
INSERT INTO public.compute_project_revisions(tenant_id,project_id,revision,spec,spec_digest,created_by)
VALUES('tenant-a','project-a',3,'{"schema_version":1,"pool_refs":[{"pool_id":"pool-a","revision":2}]}','sha256:'||repeat('a',64),'fixture');
INSERT INTO public.compute_project_pool_revision_refs(tenant_id,project_id,project_revision,pool_id,pool_revision)
VALUES('tenant-a','project-a',3,'pool-a',2);
UPDATE public.compute_projects SET current_revision=3,version=3,last_action='REVISION_PUBLISHED',last_reason_code='PUBLISHED'
WHERE tenant_id='tenant-a' AND project_id='project-a';
DO $test$ BEGIN
    IF EXISTS (SELECT 1 FROM public.compute_quota_binding_route('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','batch')) THEN
        RAISE EXCEPTION 'stale project policy followed new revision';
    END IF;
END; $test$;
ROLLBACK TO stale_project;

SAVEPOINT stale_pool;
INSERT INTO public.compute_pool_revisions(tenant_id,pool_id,revision,spec,spec_digest,created_by)
VALUES('tenant-a','pool-a',3,'{"schema_version":1,"provider_refs":[],"accelerator_refs":[{"accelerator_id":"gpu-a","revision":1}]}','sha256:'||repeat('a',64),'fixture');
INSERT INTO public.compute_pool_accelerator_revision_refs(tenant_id,pool_id,pool_revision,accelerator_id,accelerator_revision)
VALUES('tenant-a','pool-a',3,'gpu-a',1);
UPDATE public.compute_pools SET current_revision=3,version=4,last_action='REVISION_PUBLISHED',last_reason_code='PUBLISHED'
WHERE tenant_id='tenant-a' AND pool_id='pool-a';
DO $test$ BEGIN
    IF EXISTS (SELECT 1 FROM public.compute_quota_binding_route('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','batch')) THEN
        RAISE EXCEPTION 'stale pool policy followed new revision';
    END IF;
END; $test$;
ROLLBACK TO stale_pool;

SAVEPOINT drained_provider;
UPDATE public.compute_providers SET state='DRAINING',version=2,last_reason_code='DRAIN_REQUESTED'
WHERE provider_id='pool-grant-fixture';
DO $test$ BEGIN
    IF EXISTS (SELECT 1 FROM public.compute_quota_binding_route('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','batch')) THEN
        RAISE EXCEPTION 'drained provider returned a route';
    END IF;
END; $test$;
ROLLBACK TO drained_provider;

SAVEPOINT revoked_identity;
UPDATE public.compute_service_project_grants SET status='REVOKED' WHERE spiffe_id='spiffe://fixture/pool-reader';
DO $test$ BEGIN
    IF EXISTS (SELECT 1 FROM public.compute_quota_binding_route('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','batch')) THEN
        RAISE EXCEPTION 'revoked project grant returned policy';
    END IF;
END; $test$;
ROLLBACK TO revoked_identity;

SAVEPOINT suspended_project;
UPDATE public.compute_projects SET state='SUSPENDED',version=3,last_action='STATE_TRANSITIONED',last_reason_code='SUSPENDED'
WHERE tenant_id='tenant-a' AND project_id='project-a';
DO $test$ BEGIN
    IF EXISTS (SELECT 1 FROM public.compute_quota_binding_route('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','batch')) THEN
        RAISE EXCEPTION 'suspended project returned policy';
    END IF;
END; $test$;
ROLLBACK TO suspended_project;

SAVEPOINT draining_pool;
UPDATE public.compute_pools SET state='DRAINING',version=4,last_action='STATE_TRANSITIONED',last_reason_code='DRAINING'
WHERE tenant_id='tenant-a' AND pool_id='pool-a';
DO $test$ BEGIN
    IF EXISTS (SELECT 1 FROM public.compute_quota_binding_route('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','batch')) THEN
        RAISE EXCEPTION 'draining pool returned policy';
    END IF;
END; $test$;
ROLLBACK TO draining_pool;

SAVEPOINT revoked_subject;
UPDATE public.compute_service_identities SET status='REVOKED' WHERE spiffe_id='spiffe://fixture/pool-reader';
DO $test$ BEGIN
    IF EXISTS (SELECT 1 FROM public.compute_quota_binding_route('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','batch')) THEN
        RAISE EXCEPTION 'revoked subject returned policy';
    END IF;
END; $test$;
ROLLBACK TO revoked_subject;

UPDATE public.compute_quota_bindings SET revoked_at=clock_timestamp() WHERE workload_class='batch';
DO $test$ BEGIN
    IF EXISTS (SELECT 1 FROM public.compute_quota_binding_route('spiffe://fixture/pool-reader','tenant-a','project-a','pool-a','pool-grant-fixture','batch')) THEN
        RAISE EXCEPTION 'revoked binding returned policy';
    END IF;
    BEGIN
        UPDATE public.compute_quota_bindings SET revoked_at=NULL WHERE workload_class='batch';
        RAISE EXCEPTION 'revoked binding resurrected';
    EXCEPTION WHEN object_not_in_prerequisite_state THEN NULL;
    END;
END; $test$;
ROLLBACK;
\echo quota_binding_candidate=PASS postgres=real schema=rolled_back production_grant=false
