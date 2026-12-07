-- Candidate Go verifier uses its own login and the existing strict permit
-- INSERT grant. Evidence reads and identity-column lock privileges only;
-- no reservation/accounting reads, authority mutation or writer membership.
-- This is a trusted service identity, not a tenant role: its credential can
-- still issue arbitrary structurally valid permits directly via SQL.
GRANT SELECT ON public.compute_workloads,
    public.compute_allocations,
    public.compute_operations,
    public.compute_facility_placement_envelopes,
    public.compute_facility_capacity_domains,
    public.compute_facility_mapping_approvals,
    public.compute_facility_signer_keys,
    public.compute_facility_telemetry_sources,
    public.compute_facility_telemetry_samples,
    public.compute_outbox_events,
    public.compute_host_identity_bindings,
    public.compute_providers TO ccp_facility_verifier_candidate;

CREATE FUNCTION public.compute_facility_verifier_lock_only() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
    IF pg_has_role(current_user,'ccp_facility_verifier_candidate','USAGE')
       AND NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname=current_user AND rolsuper) THEN
        RAISE EXCEPTION 'facility verifier lock privilege is not mutation authority' USING ERRCODE='42501';
    END IF;
    RETURN NULL;
END;
$$;
REVOKE ALL ON FUNCTION public.compute_facility_verifier_lock_only() FROM PUBLIC;
CREATE TRIGGER facility_verifier_lock_only BEFORE UPDATE ON public.compute_workloads
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_verifier_lock_only();
GRANT UPDATE (workload_id) ON public.compute_workloads TO ccp_facility_verifier_candidate;
CREATE TRIGGER facility_verifier_lock_only BEFORE UPDATE ON public.compute_allocations
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_verifier_lock_only();
GRANT UPDATE (allocation_id) ON public.compute_allocations TO ccp_facility_verifier_candidate;
CREATE TRIGGER facility_verifier_lock_only BEFORE UPDATE ON public.compute_operations
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_verifier_lock_only();
GRANT UPDATE (compute_operation_id) ON public.compute_operations TO ccp_facility_verifier_candidate;
CREATE TRIGGER facility_verifier_lock_only BEFORE UPDATE ON public.compute_facility_placement_envelopes
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_verifier_lock_only();
GRANT UPDATE (allocation_id) ON public.compute_facility_placement_envelopes TO ccp_facility_verifier_candidate;
CREATE TRIGGER facility_verifier_lock_only BEFORE UPDATE ON public.compute_facility_capacity_domains
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_verifier_lock_only();
GRANT UPDATE (domain_id) ON public.compute_facility_capacity_domains TO ccp_facility_verifier_candidate;
CREATE TRIGGER facility_verifier_lock_only BEFORE UPDATE ON public.compute_facility_mapping_approvals
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_verifier_lock_only();
GRANT UPDATE (facility_id) ON public.compute_facility_mapping_approvals TO ccp_facility_verifier_candidate;
CREATE TRIGGER facility_verifier_lock_only BEFORE UPDATE ON public.compute_facility_signer_keys
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_verifier_lock_only();
GRANT UPDATE (facility_id) ON public.compute_facility_signer_keys TO ccp_facility_verifier_candidate;
CREATE TRIGGER facility_verifier_lock_only BEFORE UPDATE ON public.compute_facility_telemetry_sources
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_verifier_lock_only();
GRANT UPDATE (domain_id) ON public.compute_facility_telemetry_sources TO ccp_facility_verifier_candidate;
CREATE TRIGGER facility_verifier_lock_only BEFORE UPDATE ON public.compute_facility_telemetry_samples
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_verifier_lock_only();
GRANT UPDATE (domain_id) ON public.compute_facility_telemetry_samples TO ccp_facility_verifier_candidate;
