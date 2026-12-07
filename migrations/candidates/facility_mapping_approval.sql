-- Isolated administrative candidate: first approval only, no rotation or
-- production grants. A revoked/expired record never authorizes a new hold.
CREATE TABLE public.compute_facility_mapping_approvals (
    facility_id TEXT PRIMARY KEY CHECK (facility_id ~ '^[A-Za-z0-9][A-Za-z0-9._:-]{0,255}$'),
    topology_revision TEXT NOT NULL CHECK (topology_revision ~ '^[A-Za-z0-9][A-Za-z0-9._:-]{0,255}$'),
    topology_digest TEXT NOT NULL CHECK (topology_digest ~ '^sha256:[a-f0-9]{64}$'),
    mapping_digest TEXT NOT NULL CHECK (mapping_digest ~ '^sha256:[a-f0-9]{64}$'),
    authority_id TEXT NOT NULL CHECK (authority_id ~ '^[A-Za-z0-9][A-Za-z0-9._:-]{0,255}$'),
    approval_evidence_digest TEXT NOT NULL CHECK (approval_evidence_digest ~ '^sha256:[a-f0-9]{64}$'),
    approved_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    valid_until TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ,
    CHECK (isfinite(approved_at) AND isfinite(valid_until) AND approved_at < valid_until),
    CHECK (revoked_at IS NULL OR (isfinite(revoked_at) AND revoked_at >= approved_at))
);

CREATE FUNCTION public.compute_facility_mapping_approval_guard() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.revoked_at IS NOT NULL OR NEW.approved_at > clock_timestamp() OR NEW.valid_until <= clock_timestamp() THEN
            RAISE EXCEPTION 'invalid initial mapping approval' USING ERRCODE = '23514';
        END IF;
        RETURN NEW;
    END IF;
    IF TG_OP = 'UPDATE' THEN
        IF OLD.revoked_at IS NOT NULL OR NEW.revoked_at IS NULL
           OR NEW.revoked_at > clock_timestamp()
           OR ROW(NEW.facility_id, NEW.topology_revision, NEW.topology_digest, NEW.mapping_digest,
                  NEW.authority_id, NEW.approval_evidence_digest, NEW.approved_at, NEW.valid_until)
              IS DISTINCT FROM
              ROW(OLD.facility_id, OLD.topology_revision, OLD.topology_digest, OLD.mapping_digest,
                  OLD.authority_id, OLD.approval_evidence_digest, OLD.approved_at, OLD.valid_until) THEN
            RAISE EXCEPTION 'mapping approval is immutable except for first revocation' USING ERRCODE = '23514';
        END IF;
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'mapping approval history cannot be removed' USING ERRCODE = '23514';
END;
$$;

CREATE TRIGGER compute_facility_mapping_approval_row_guard
    BEFORE INSERT OR UPDATE OR DELETE ON public.compute_facility_mapping_approvals
    FOR EACH ROW EXECUTE FUNCTION public.compute_facility_mapping_approval_guard();
CREATE TRIGGER compute_facility_mapping_approval_truncate_guard
    BEFORE TRUNCATE ON public.compute_facility_mapping_approvals
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_mapping_approval_guard();

REVOKE ALL ON public.compute_facility_mapping_approvals FROM PUBLIC;
REVOKE ALL ON FUNCTION public.compute_facility_mapping_approval_guard() FROM PUBLIC;
