-- Fresh-database candidate only. A verifier-issued, immutable plan must bind
-- every receipt field; legacy structural permit fixtures are not eligible.
-- No runtime EXECUTE, ledger INSERT, or SECURITY DEFINER grant is introduced.
LOCK TABLE public.compute_facility_reservation_permits,
    public.compute_facility_reservation_permit_claims,
    public.compute_facility_capacity_reservations IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.compute_facility_reservation_permits)
       OR EXISTS (SELECT 1 FROM public.compute_facility_reservation_permit_claims)
       OR EXISTS (SELECT 1 FROM public.compute_facility_capacity_reservations) THEN
        RAISE EXCEPTION 'facility permit plan requires empty candidate ledger' USING ERRCODE='55000';
    END IF;
END;
$$;
ALTER TABLE public.compute_facility_reservation_permits
    ALTER COLUMN receipt_plan SET NOT NULL,
    ADD CHECK ((jsonb_typeof(receipt_plan)='object'
        AND receipt_plan->>'version'='ccp-facility-reservation-plan-v1'
        AND jsonb_typeof(receipt_plan->'approval')='object'
        AND jsonb_typeof(receipt_plan->'binding')='object'
        AND jsonb_typeof(receipt_plan->'placement')='object'
        AND CASE WHEN jsonb_typeof(receipt_plan->'domains')='array'
            THEN jsonb_array_length(receipt_plan->'domains') BETWEEN 1 AND 64 ELSE FALSE END
        AND octet_length(receipt_plan::text)<=262144) IS TRUE);

-- A dedicated deferred check complements (not replaces) the demand-set,
-- authority and global capacity fence. Compare typed values, including
-- normalized timestamps, independent of JSON object ordering or timezone.
CREATE FUNCTION public.compute_facility_permit_plan_fence() RETURNS trigger
LANGUAGE plpgsql SECURITY INVOKER SET search_path=pg_catalog AS $$
DECLARE
    plan JSONB;
    n BIGINT;
    distinct_domains BIGINT;
    mismatched BIGINT;
    actual BIGINT;
BEGIN
    SELECT p.receipt_plan INTO STRICT plan
    FROM public.compute_facility_reservation_permit_claims c
    JOIN public.compute_facility_reservation_permits p USING(permit_id,allocation_id)
    WHERE c.allocation_id=NEW.allocation_id;

    SELECT count(*),count(DISTINCT ROW(x.domain_id,x.kind)),
        count(*) FILTER (WHERE r.allocation_id IS NULL
            OR ROW(r.domain_revision,r.watts,r.evidence_digest,r.evidence_valid_until,
                   r.qualification_evidence_type,r.qualification_revision,r.qualification_evidence_digest,
                   r.qualification_valid_until,r.qualification_watts,
                   r.topology_revision,r.topology_evidence_digest,r.topology_valid_until,r.topology_manifest_digest,
                   r.telemetry_mode,r.telemetry_source_id,r.telemetry_key_digest,r.signed_approval_receipt)
            IS DISTINCT FROM
               ROW(x.domain_revision,x.watts,x.evidence_digest,x.evidence_valid_until,
                   x.qualification_evidence_type,x.qualification_revision,x.qualification_evidence_digest,
                   x.qualification_valid_until,x.qualification_watts,
                   x.topology_revision,x.topology_evidence_digest,x.topology_valid_until,x.topology_manifest_digest,
                   x.telemetry_mode,x.telemetry_source_id,x.telemetry_key_digest,plan->'approval'))
    INTO n,distinct_domains,mismatched
    FROM jsonb_to_recordset(plan->'domains') AS x(
        domain_id TEXT,kind TEXT,domain_revision BIGINT,watts BIGINT,evidence_digest TEXT,evidence_valid_until TIMESTAMPTZ,
        qualification_evidence_type TEXT,qualification_revision BIGINT,qualification_evidence_digest TEXT,
        qualification_valid_until TIMESTAMPTZ,qualification_watts BIGINT,
        topology_revision BIGINT,topology_evidence_digest TEXT,topology_valid_until TIMESTAMPTZ,topology_manifest_digest TEXT,
        telemetry_mode TEXT,telemetry_source_id TEXT,telemetry_key_digest TEXT)
    LEFT JOIN public.compute_facility_capacity_reservations r
        ON r.allocation_id=NEW.allocation_id AND r.domain_id=x.domain_id AND r.kind=x.kind;
    SELECT count(*) INTO actual FROM public.compute_facility_capacity_reservations
        WHERE allocation_id=NEW.allocation_id;
    IF n NOT BETWEEN 1 AND 64 OR n<>distinct_domains OR n<>actual OR mismatched<>0 THEN
        RAISE EXCEPTION 'facility permit receipt plan does not match complete reservation' USING ERRCODE='55000';
    END IF;
    RETURN NULL;
END;
$$;
REVOKE ALL ON FUNCTION public.compute_facility_permit_plan_fence() FROM PUBLIC;
CREATE CONSTRAINT TRIGGER facility_permit_plan_claim_complete AFTER INSERT
    ON public.compute_facility_reservation_permit_claims DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION public.compute_facility_permit_plan_fence();
CREATE CONSTRAINT TRIGGER facility_permit_plan_reservation_complete AFTER INSERT
    ON public.compute_facility_capacity_reservations DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION public.compute_facility_permit_plan_fence();
