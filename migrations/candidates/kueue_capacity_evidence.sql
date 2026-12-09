-- Unmounted candidate: one absolute logical byte reservation per Allocation.
-- No budget admission, physical capacity claim, release or runtime grants.
-- Use only in disposable acceptance until schema and writer roles converge.
CREATE TABLE public.kueue_capacity_reservation_evidence (
    tenant_id TEXT NOT NULL,
    allocation_id TEXT NOT NULL,
    workload_id TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    create_operation_id TEXT NOT NULL,
    namespace TEXT NOT NULL,
    desired_generation BIGINT NOT NULL CHECK (desired_generation > 0),
    read_sequence BIGINT NOT NULL CHECK (read_sequence > 0),
    reserved_bytes BIGINT NOT NULL CHECK (reserved_bytes > 0),
    evidence JSONB NOT NULL CHECK (
        pg_catalog.jsonb_typeof(evidence) = 'object'
        AND pg_catalog.octet_length(evidence::text) <= 262144
    ),
    evidence_digest TEXT NOT NULL CHECK (evidence_digest ~ '^sha256:[0-9a-f]{64}$'),
    PRIMARY KEY (tenant_id, allocation_id),
    FOREIGN KEY (allocation_id, workload_id, tenant_id, provider_id, desired_generation)
        REFERENCES public.compute_allocations (allocation_id, workload_id, tenant_id, provider_id, desired_generation),
    FOREIGN KEY (create_operation_id, workload_id, tenant_id, provider_id, desired_generation)
        REFERENCES public.compute_operations (compute_operation_id, workload_id, tenant_id, provider_id, desired_generation),
    FOREIGN KEY (namespace, tenant_id, create_operation_id)
        REFERENCES public.kueue_job_create_pins (namespace, tenant_id, operation_id),
    CHECK ((evidence#>>'{CreatePin,Namespace}') IS NOT DISTINCT FROM namespace),
    CHECK ((evidence#>>'{CreatePin,Request,TenantID}') IS NOT DISTINCT FROM tenant_id),
    CHECK ((evidence#>>'{CreatePin,Request,WorkloadID}') IS NOT DISTINCT FROM workload_id),
    CHECK ((evidence#>>'{CreatePin,Request,ProviderID}') IS NOT DISTINCT FROM provider_id),
    CHECK ((evidence#>>'{CreatePin,Request,OperationID}') IS NOT DISTINCT FROM create_operation_id),
    CHECK ((evidence#>>'{CreatePin,Request,DesiredGeneration}') IS NOT DISTINCT FROM desired_generation::text),
    CHECK ((evidence#>>'{Reservation,ReadSequence}') IS NOT DISTINCT FROM read_sequence::text),
    CHECK ((evidence#>>'{Reservation,ReservedBytes}') IS NOT DISTINCT FROM reserved_bytes::text)
);

CREATE FUNCTION public.kueue_capacity_reservation_evidence_guard()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, pg_temp
AS $guard$
BEGIN
    IF TG_OP <> 'UPDATE' THEN
        RAISE EXCEPTION 'logical capacity evidence cannot be removed' USING ERRCODE = '55000';
    END IF;
    IF NEW.tenant_id IS DISTINCT FROM OLD.tenant_id
        OR NEW.allocation_id IS DISTINCT FROM OLD.allocation_id
        OR NEW.workload_id IS DISTINCT FROM OLD.workload_id
        OR NEW.provider_id IS DISTINCT FROM OLD.provider_id
        OR NEW.create_operation_id IS DISTINCT FROM OLD.create_operation_id
        OR NEW.namespace IS DISTINCT FROM OLD.namespace
        OR NEW.desired_generation IS DISTINCT FROM OLD.desired_generation
        OR NEW.reserved_bytes IS DISTINCT FROM OLD.reserved_bytes
        OR NEW.read_sequence <= OLD.read_sequence
        OR NEW.evidence#>'{CreatePin}' IS DISTINCT FROM OLD.evidence#>'{CreatePin}'
        OR NEW.evidence#>'{Reservation,Mapping}' IS DISTINCT FROM OLD.evidence#>'{Reservation,Mapping}'
        OR NEW.evidence#>'{Reservation,PodSet}' IS DISTINCT FROM OLD.evidence#>'{Reservation,PodSet}' THEN
        RAISE EXCEPTION 'logical capacity evidence identity, charge or order changed' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$guard$;

CREATE TRIGGER kueue_capacity_reservation_evidence_guard_row
BEFORE UPDATE OR DELETE ON public.kueue_capacity_reservation_evidence
FOR EACH ROW EXECUTE FUNCTION public.kueue_capacity_reservation_evidence_guard();
CREATE TRIGGER kueue_capacity_reservation_evidence_guard_truncate
BEFORE TRUNCATE ON public.kueue_capacity_reservation_evidence
FOR EACH STATEMENT EXECUTE FUNCTION public.kueue_capacity_reservation_evidence_guard();
ALTER TABLE public.kueue_capacity_reservation_evidence ENABLE ALWAYS TRIGGER kueue_capacity_reservation_evidence_guard_row;
ALTER TABLE public.kueue_capacity_reservation_evidence ENABLE ALWAYS TRIGGER kueue_capacity_reservation_evidence_guard_truncate;
REVOKE ALL ON TABLE public.kueue_capacity_reservation_evidence FROM PUBLIC;
REVOKE ALL ON FUNCTION public.kueue_capacity_reservation_evidence_guard() FROM PUBLIC;
