-- Administrative, empty-ledger candidate cutover only. Execute inside a
-- single transaction on a quiesced disposable database. No migration/grants
-- to production, no conversion or release of existing capacity.
LOCK TABLE ccp_thermal_shadow_candidate.facility_budgets,
    ccp_thermal_shadow_candidate.reservations,
    ccp_thermal_shadow_candidate.charges,
    ccp_thermal_shadow_candidate.joint_evidence,
    ccp_thermal_shadow_candidate.power_charges,
    ccp_thermal_shadow_candidate.release_preflights,
    public.compute_facility_capacity_reservations IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM ccp_thermal_shadow_candidate.reservations)
       OR EXISTS (SELECT 1 FROM ccp_thermal_shadow_candidate.charges)
       OR EXISTS (SELECT 1 FROM ccp_thermal_shadow_candidate.joint_evidence)
       OR EXISTS (SELECT 1 FROM ccp_thermal_shadow_candidate.power_charges)
       OR EXISTS (SELECT 1 FROM ccp_thermal_shadow_candidate.release_preflights)
       OR EXISTS (SELECT 1 FROM public.compute_facility_capacity_reservations) THEN
        RAISE EXCEPTION 'facility cutover requires empty accounting ledgers' USING ERRCODE='23514';
    END IF;
END;
$$;

CREATE FUNCTION ccp_thermal_shadow_candidate.reject_cutover_write() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    RAISE EXCEPTION 'facility shadow candidate is frozen' USING ERRCODE='55000';
END;
$$;
DO $$
DECLARE relation_name text;
BEGIN
    FOREACH relation_name IN ARRAY ARRAY['facility_budgets','reservations','charges',
        'joint_evidence','power_charges','release_preflights'] LOOP
        EXECUTE format('CREATE TRIGGER facility_cutover_freeze BEFORE INSERT OR UPDATE OR DELETE OR TRUNCATE ON ccp_thermal_shadow_candidate.%I FOR EACH STATEMENT EXECUTE FUNCTION ccp_thermal_shadow_candidate.reject_cutover_write()', relation_name);
    END LOOP;
END;
$$;
REVOKE ALL ON FUNCTION ccp_thermal_shadow_candidate.reject_cutover_write() FROM PUBLIC;

-- This rejects the unsigned legacy insert path. It is not a substitute for
-- restricted runtime privileges or a SECURITY DEFINER admission protocol.
CREATE FUNCTION public.compute_facility_require_signed_hold() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF NEW.signed_request_digest IS NULL OR NEW.signed_approval_receipt IS NULL THEN
        RAISE EXCEPTION 'facility cutover requires signed reservation provenance' USING ERRCODE='55000';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER compute_facility_require_signed_hold
    BEFORE INSERT ON public.compute_facility_capacity_reservations
    FOR EACH ROW EXECUTE FUNCTION public.compute_facility_require_signed_hold();
REVOKE ALL ON FUNCTION public.compute_facility_require_signed_hold() FROM PUBLIC;
