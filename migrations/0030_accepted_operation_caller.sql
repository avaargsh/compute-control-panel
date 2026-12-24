-- Durable first-caller provenance for accepted CREATE and DELETE operations.
-- Forward-only addition; existing rows remain NULL and cannot establish protected caller provenance.
ALTER TABLE public.compute_operations
 ADD COLUMN accepted_caller_subject text,
 ADD COLUMN accepted_request_digest text,
 ADD CONSTRAINT compute_operations_accepted_caller_pair CHECK (
   (accepted_caller_subject IS NULL AND accepted_request_digest IS NULL)
   OR (accepted_caller_subject IS NOT NULL AND accepted_request_digest IS NOT NULL
       AND length(accepted_caller_subject) BETWEEN 1 AND 2048
       AND accepted_caller_subject = btrim(accepted_caller_subject)
       AND accepted_request_digest ~ '^sha256:[a-f0-9]{64}$'
       AND operation_kind IN ('CREATE','DELETE'))
 );

CREATE FUNCTION public.compute_operation_accepted_caller_immutable() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog, public AS $$
BEGIN
 IF OLD.accepted_caller_subject IS DISTINCT FROM NEW.accepted_caller_subject
    OR OLD.accepted_request_digest IS DISTINCT FROM NEW.accepted_request_digest THEN
   RAISE EXCEPTION 'accepted caller provenance is immutable' USING ERRCODE='23514';
 END IF;
 IF OLD.accepted_caller_subject IS NOT NULL AND (
   OLD.compute_operation_id IS DISTINCT FROM NEW.compute_operation_id OR
   OLD.tenant_id IS DISTINCT FROM NEW.tenant_id OR
   OLD.workload_id IS DISTINCT FROM NEW.workload_id OR
   OLD.operation_kind IS DISTINCT FROM NEW.operation_kind OR
   OLD.desired_generation IS DISTINCT FROM NEW.desired_generation OR
   OLD.idempotency_key IS DISTINCT FROM NEW.idempotency_key OR
   OLD.provider_request_digest IS DISTINCT FROM NEW.provider_request_digest
 ) THEN
   RAISE EXCEPTION 'accepted caller operation identity is immutable' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER compute_operation_accepted_caller_immutable
 BEFORE UPDATE ON public.compute_operations FOR EACH ROW
 EXECUTE FUNCTION public.compute_operation_accepted_caller_immutable();
