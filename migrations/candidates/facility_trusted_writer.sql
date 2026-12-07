-- Candidate trusted service identity, not a tenant-accessible SQL role.
-- Existing Go verification remains the trust boundary: the service login
-- CAN insert candidate receipts directly. It must not be shared with clients.
-- Row locks require UPDATE privilege on at least one column. Grant only the
-- identity column, then prohibit actual UPDATE via statement-level guards.
CREATE ROLE ccp_facility_writer_candidate
    NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
GRANT USAGE ON SCHEMA public TO ccp_facility_writer_candidate;
GRANT SELECT ON public.compute_workloads,
    public.compute_allocations,
    public.compute_operations,
    public.compute_facility_placement_envelopes,
    public.compute_facility_capacity_domains,
    public.compute_facility_mapping_approvals,
    public.compute_facility_signer_keys,
    public.compute_facility_telemetry_sources,
    public.compute_outbox_events,
    public.compute_host_identity_bindings,
    public.compute_providers,
    public.compute_facility_telemetry_samples,
    public.compute_facility_capacity_reservations,
    public.compute_facility_capacity_accounting TO ccp_facility_writer_candidate;

CREATE FUNCTION public.compute_facility_writer_lock_only() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF pg_has_role(current_user, 'ccp_facility_writer_candidate', 'USAGE')
       AND NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname=current_user AND rolsuper) THEN
        RAISE EXCEPTION 'facility writer lock privilege is not mutation authority' USING ERRCODE='42501';
    END IF;
    RETURN NULL;
END;
$$;
REVOKE ALL ON FUNCTION public.compute_facility_writer_lock_only() FROM PUBLIC;
CREATE TRIGGER facility_writer_lock_only BEFORE UPDATE ON public.compute_workloads
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_writer_lock_only();
GRANT UPDATE (workload_id) ON public.compute_workloads TO ccp_facility_writer_candidate;
CREATE TRIGGER facility_writer_lock_only BEFORE UPDATE ON public.compute_allocations
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_writer_lock_only();
GRANT UPDATE (allocation_id) ON public.compute_allocations TO ccp_facility_writer_candidate;
CREATE TRIGGER facility_writer_lock_only BEFORE UPDATE ON public.compute_operations
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_writer_lock_only();
GRANT UPDATE (compute_operation_id) ON public.compute_operations TO ccp_facility_writer_candidate;
CREATE TRIGGER facility_writer_lock_only BEFORE UPDATE ON public.compute_facility_placement_envelopes
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_writer_lock_only();
GRANT UPDATE (allocation_id) ON public.compute_facility_placement_envelopes TO ccp_facility_writer_candidate;
CREATE TRIGGER facility_writer_lock_only BEFORE UPDATE ON public.compute_facility_capacity_domains
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_writer_lock_only();
GRANT UPDATE (domain_id) ON public.compute_facility_capacity_domains TO ccp_facility_writer_candidate;
CREATE TRIGGER facility_writer_lock_only BEFORE UPDATE ON public.compute_facility_mapping_approvals
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_writer_lock_only();
GRANT UPDATE (facility_id) ON public.compute_facility_mapping_approvals TO ccp_facility_writer_candidate;
CREATE TRIGGER facility_writer_lock_only BEFORE UPDATE ON public.compute_facility_signer_keys
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_writer_lock_only();
GRANT UPDATE (facility_id) ON public.compute_facility_signer_keys TO ccp_facility_writer_candidate;
CREATE TRIGGER facility_writer_lock_only BEFORE UPDATE ON public.compute_facility_telemetry_sources
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_writer_lock_only();
GRANT UPDATE (domain_id) ON public.compute_facility_telemetry_sources TO ccp_facility_writer_candidate;
CREATE TRIGGER facility_writer_lock_only BEFORE UPDATE ON public.compute_facility_telemetry_samples
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_writer_lock_only();
GRANT UPDATE (domain_id) ON public.compute_facility_telemetry_samples TO ccp_facility_writer_candidate;
GRANT INSERT (allocation_id,workload_id,tenant_id,provider_id,desired_generation,create_operation_id,
    domain_id,kind,domain_revision,watts,evidence_digest,evidence_valid_until,
    qualification_evidence_type,qualification_revision,qualification_evidence_digest,qualification_valid_until,qualification_watts,
    topology_revision,topology_evidence_digest,topology_valid_until,topology_manifest_digest,
    telemetry_mode,telemetry_source_id,telemetry_key_digest,signed_request_digest,signed_approval_receipt,reserved_at)
    ON public.compute_facility_capacity_reservations TO ccp_facility_writer_candidate;
