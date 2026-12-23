-- Test-only: caller must supply the actual isolated administrator-observed UIDs.
\set ON_ERROR_STOP on
BEGIN;
DO $check$ BEGIN
    IF current_database() <> 'ccp_quota_ci' THEN RAISE EXCEPTION 'expected disposable ccp_quota_ci'; END IF;
END; $check$;
INSERT INTO public.compute_quota_bindings(tenant_id,project_id,project_revision,pool_id,pool_revision,provider_id,workload_class,cluster_namespace_uid,
    namespace_name,namespace_uid,local_queue_name,local_queue_uid,cluster_queue_name,cluster_queue_uid,flavor_name,flavor_uid,not_before,expires_at)
SELECT 'tenant-a','project-a',2,'pool-a',2,'pool-grant-fixture',class,:'anchor',
    'ccp-route-test',:'ns','ccp-route-lq',:'lq','ccp-route-cq',:'cq','ccp-route-flavor',:'flavor',
    clock_timestamp()-interval '1 minute',clock_timestamp()+interval '10 minutes'
FROM (VALUES ('real-route'),('real-revoke')) x(class);
COMMIT;
