-- Companion evidence for migration 0025. Do not rewrite old snapshots/digests.
-- This is structural history, not authenticated collector or release authority.
CREATE TABLE public.kueue_pre_delete_queue_history (
    namespace TEXT NOT NULL,
    tenant_id TEXT NOT NULL,
    delete_operation_id TEXT NOT NULL,
    snapshot_digest TEXT NOT NULL CHECK (snapshot_digest ~ '^sha256:[0-9a-f]{64}$'),
    queue_evidence JSONB NOT NULL CHECK (
        pg_catalog.jsonb_typeof(queue_evidence) = 'object'
        AND pg_catalog.octet_length(queue_evidence::text) <= 262144
    ),
    evidence_digest TEXT NOT NULL CHECK (evidence_digest ~ '^sha256:[0-9a-f]{64}$'),
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT pg_catalog.clock_timestamp(),
    PRIMARY KEY (namespace, tenant_id, delete_operation_id),
    FOREIGN KEY (namespace, tenant_id, delete_operation_id)
      REFERENCES public.kueue_job_pre_delete_dra_snapshots (namespace, tenant_id, delete_operation_id)
);

CREATE FUNCTION public.kueue_pre_delete_queue_history_insert_guard()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, pg_temp
AS $guard$
DECLARE
    s public.kueue_job_pre_delete_dra_snapshots%ROWTYPE;
    q JSONB := NEW.queue_evidence;
BEGIN
    SELECT * INTO s FROM public.kueue_job_pre_delete_dra_snapshots
     WHERE namespace = NEW.namespace AND tenant_id = NEW.tenant_id
       AND delete_operation_id = NEW.delete_operation_id;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'queue history requires existing pre-delete snapshot' USING ERRCODE = '23503';
    END IF;
    -- Serialize with the original snapshot and tombstone insertion guards.
    PERFORM 1 FROM public.kueue_job_create_pins
     WHERE namespace = s.namespace AND tenant_id = s.tenant_id
       AND operation_id = s.create_operation_id FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'queue history requires CREATE pin' USING ERRCODE = '23503';
    END IF;
    IF NEW.snapshot_digest <> s.snapshot_digest OR
       q->>'Stage' IS DISTINCT FROM 'POD_PLACED' OR
       q#>>'{Job,TenantID}' IS DISTINCT FROM s.tenant_id OR
       q#>>'{Job,JobTenantID}' IS DISTINCT FROM s.tenant_id OR
       q#>>'{Job,WorkloadID}' IS DISTINCT FROM s.workload_id OR
       q#>>'{Job,JobWorkloadID}' IS DISTINCT FROM s.workload_id OR
       q#>>'{Job,DesiredGeneration}' IS DISTINCT FROM s.create_generation::text OR
       q#>>'{Job,JobDesiredGeneration}' IS DISTINCT FROM s.create_generation::text OR
       q#>'{Job,Job}' IS DISTINCT FROM pg_catalog.jsonb_build_object(
           'Namespace',s.namespace,'Name',s.job_name,'UID',s.job_uid,'ResourceVersion',s.job_resource_version) OR
       q#>'{Job,KueueWorkload}' IS DISTINCT FROM pg_catalog.jsonb_build_object(
           'Namespace',s.namespace,'Name',s.kueue_workload_name,'UID',s.kueue_workload_uid,'ResourceVersion',s.kueue_workload_resource_version) OR
       q#>'{Job,Pod}' IS DISTINCT FROM pg_catalog.jsonb_build_object(
           'Namespace',s.namespace,'Name',s.pod_name,'UID',s.pod_uid,'ResourceVersion',s.pod_resource_version) OR
       q#>>'{Job,KueueOwnerJobUID}' IS DISTINCT FROM s.job_uid OR
       q#>>'{Job,PodOwnerJobUID}' IS DISTINCT FROM s.job_uid OR
       q#>>'{Job,PodNodeName}' IS DISTINCT FROM s.node_name OR
       q#>'{Job,PodScheduled}' IS DISTINCT FROM 'true'::jsonb OR
       q#>'{Job,KueueAdmitted}' IS DISTINCT FROM 'true'::jsonb OR
       q#>'{Job,KueueQuotaReserved}' IS DISTINCT FROM 'true'::jsonb OR
       q#>>'{Job,KueueAdmissionCondition,Status}' IS DISTINCT FROM 'True' OR
       q#>>'{Job,KueueQuotaCondition,Status}' IS DISTINCT FROM 'True' OR
       q#>>'{LocalQueue,Namespace}' IS DISTINCT FROM s.namespace OR
       q#>>'{ClusterQueue,Namespace}' IS DISTINCT FROM '' OR
       q#>>'{Job,KueueClusterQueue}' IS DISTINCT FROM q#>>'{ClusterQueue,Name}' OR
       COALESCE(pg_catalog.btrim(q#>>'{LocalQueue,Name}'),'') = '' OR
       COALESCE(pg_catalog.btrim(q#>>'{LocalQueue,UID}'),'') = '' OR
       COALESCE(pg_catalog.btrim(q#>>'{LocalQueue,ResourceVersion}'),'') = '' OR
       COALESCE(pg_catalog.btrim(q#>>'{ClusterQueue,Name}'),'') = '' OR
       COALESCE(pg_catalog.btrim(q#>>'{ClusterQueue,UID}'),'') = '' OR
       COALESCE(pg_catalog.btrim(q#>>'{ClusterQueue,ResourceVersion}'),'') = '' THEN
        RAISE EXCEPTION 'queue history does not match exact snapshot lineage' USING ERRCODE = '23514';
    END IF;
    IF EXISTS (
        SELECT 1 FROM public.kueue_job_delete_tombstones
        WHERE namespace = s.namespace AND
          ((tenant_id = s.tenant_id AND operation_id = s.delete_operation_id)
           OR (job_name = s.job_name AND job_uid = s.job_uid))
    ) THEN
        RAISE EXCEPTION 'queue history must precede DELETE intent' USING ERRCODE = '55000';
    END IF;
    NEW.recorded_at := pg_catalog.clock_timestamp();
    RETURN NEW;
END;
$guard$;

CREATE TRIGGER kueue_pre_delete_queue_history_before_insert
BEFORE INSERT ON public.kueue_pre_delete_queue_history
FOR EACH ROW EXECUTE FUNCTION public.kueue_pre_delete_queue_history_insert_guard();
CREATE TRIGGER kueue_pre_delete_queue_history_no_update_delete
BEFORE UPDATE OR DELETE ON public.kueue_pre_delete_queue_history
FOR EACH ROW EXECUTE FUNCTION public.kueue_job_pre_delete_dra_snapshot_guard();
CREATE TRIGGER kueue_pre_delete_queue_history_no_truncate
BEFORE TRUNCATE ON public.kueue_pre_delete_queue_history
FOR EACH STATEMENT EXECUTE FUNCTION public.kueue_job_pre_delete_dra_snapshot_guard();

ALTER TABLE public.kueue_pre_delete_queue_history ENABLE ALWAYS TRIGGER kueue_pre_delete_queue_history_before_insert;
ALTER TABLE public.kueue_pre_delete_queue_history ENABLE ALWAYS TRIGGER kueue_pre_delete_queue_history_no_update_delete;
ALTER TABLE public.kueue_pre_delete_queue_history ENABLE ALWAYS TRIGGER kueue_pre_delete_queue_history_no_truncate;

REVOKE ALL ON TABLE public.kueue_pre_delete_queue_history FROM PUBLIC;
REVOKE ALL ON FUNCTION public.kueue_pre_delete_queue_history_insert_guard() FROM PUBLIC;
GRANT SELECT, INSERT ON public.kueue_pre_delete_queue_history TO ccp_kueue_job_binding;
GRANT EXECUTE ON FUNCTION public.kueue_pre_delete_queue_history_insert_guard() TO ccp_kueue_job_binding;
