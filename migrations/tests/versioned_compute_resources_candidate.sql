-- Disposable CI only. Do not apply candidate DDL to a deployed database.
\set ON_ERROR_STOP on
BEGIN;
\ir ../candidates/versioned_compute_resources.sql

\ir ../candidates/compute_pool_roles.sql
\ir ../candidates/compute_pool_read_grants.sql
\ir fixtures/versioned_pool_grant_seed.sql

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
