INSERT INTO public.compute_quota_bindings(tenant_id,project_id,project_revision,pool_id,pool_revision,provider_id,workload_class,cluster_namespace_uid,
    namespace_name,namespace_uid,local_queue_name,local_queue_uid,cluster_queue_name,cluster_queue_uid,flavor_name,flavor_uid,not_before,expires_at)
SELECT 'tenant-a','project-a',2,'pool-a',2,'pool-grant-fixture',class,'system-uid',
    'tenant-a-ns','ns-uid','tenant-a-queue','lq-uid','cluster-queue','cq-uid','gpu-flavor','flavor-uid',nb,expiry
FROM (VALUES ('batch',clock_timestamp()-interval '1 minute',clock_timestamp()+interval '10 minutes'),
             ('future',clock_timestamp()+interval '1 hour',clock_timestamp()+interval '2 hours'),
             ('expired',clock_timestamp()-interval '2 hours',clock_timestamp()-interval '1 hour')) x(class,nb,expiry);
