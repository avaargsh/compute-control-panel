-- Candidate-only independent signer fingerprint registry. Administrative
-- provisioning is outside the tenant request path. New keys need new IDs;
-- an existing record can only be revoked, never replaced or resurrected.
-- No production grants, raw key archive or enrollment endpoint.
CREATE TABLE public.compute_facility_signer_keys (
    facility_id TEXT NOT NULL CHECK (facility_id ~ '^[A-Za-z0-9][A-Za-z0-9._:-]{0,255}$'),
    role TEXT NOT NULL CHECK (role IN ('power-budget','power-demand','cooling-budget','cooling-demand')),
    authority_id TEXT NOT NULL CHECK (authority_id ~ '^[A-Za-z0-9][A-Za-z0-9._:-]{0,255}$'),
    key_id TEXT NOT NULL CHECK (key_id ~ '^[A-Za-z0-9][A-Za-z0-9._:-]{0,255}$'),
    public_key_sha256 TEXT NOT NULL CHECK (public_key_sha256 ~ '^sha256:[a-f0-9]{64}$'),
    registration_evidence_digest TEXT NOT NULL CHECK (registration_evidence_digest ~ '^sha256:[a-f0-9]{64}$'),
    valid_from TIMESTAMPTZ NOT NULL,
    valid_until TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ,
    PRIMARY KEY (facility_id,role,authority_id,key_id),
    CHECK (isfinite(valid_from) AND isfinite(valid_until) AND valid_from < valid_until),
    CHECK (revoked_at IS NULL OR (isfinite(revoked_at) AND revoked_at >= valid_from))
);

CREATE FUNCTION public.compute_facility_signer_key_guard() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.revoked_at IS NOT NULL OR NEW.valid_from > clock_timestamp()
           OR NEW.valid_until <= clock_timestamp() THEN
            RAISE EXCEPTION 'invalid initial signer registration' USING ERRCODE='23514';
        END IF;
        RETURN NEW;
    END IF;
    IF TG_OP = 'UPDATE' THEN
        IF OLD.revoked_at IS NOT NULL OR NEW.revoked_at IS NULL
           OR NEW.revoked_at > clock_timestamp()
           OR ROW(NEW.facility_id,NEW.role,NEW.authority_id,NEW.key_id,NEW.public_key_sha256,
                  NEW.registration_evidence_digest,NEW.valid_from,NEW.valid_until)
              IS DISTINCT FROM
              ROW(OLD.facility_id,OLD.role,OLD.authority_id,OLD.key_id,OLD.public_key_sha256,
                  OLD.registration_evidence_digest,OLD.valid_from,OLD.valid_until) THEN
            RAISE EXCEPTION 'signer registration is immutable except first revocation' USING ERRCODE='23514';
        END IF;
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'signer history cannot be removed' USING ERRCODE='23514';
END;
$$;
CREATE TRIGGER compute_facility_signer_key_row_guard
    BEFORE INSERT OR UPDATE OR DELETE ON public.compute_facility_signer_keys
    FOR EACH ROW EXECUTE FUNCTION public.compute_facility_signer_key_guard();
CREATE TRIGGER compute_facility_signer_key_truncate_guard
    BEFORE TRUNCATE ON public.compute_facility_signer_keys
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_signer_key_guard();
REVOKE ALL ON public.compute_facility_signer_keys FROM PUBLIC;
REVOKE ALL ON FUNCTION public.compute_facility_signer_key_guard() FROM PUBLIC;
