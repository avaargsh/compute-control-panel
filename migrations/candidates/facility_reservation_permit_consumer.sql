-- Candidate least-privilege reservation consumer identity.
-- This role may submit reservation rows only after the private permit claim
-- path is enabled. It cannot issue permits or read permit/claim internals.
CREATE ROLE ccp_facility_permit_executor_candidate
    NOLOGIN INHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;

CREATE ROLE ccp_facility_consumer_candidate
    NOLOGIN INHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;

GRANT ccp_facility_writer_candidate TO ccp_facility_permit_executor_candidate;
GRANT ccp_facility_writer_candidate TO ccp_facility_consumer_candidate;
GRANT USAGE ON SCHEMA public TO ccp_facility_consumer_candidate;

GRANT INSERT (allocation_id,workload_id,tenant_id,provider_id,desired_generation,create_operation_id,
    domain_id,kind,domain_revision,watts,evidence_digest,evidence_valid_until,
    qualification_evidence_type,qualification_revision,qualification_evidence_digest,qualification_valid_until,qualification_watts,
    topology_revision,topology_evidence_digest,topology_valid_until,topology_manifest_digest,
    telemetry_mode,telemetry_source_id,telemetry_key_digest,signed_request_digest,signed_approval_receipt,reserved_at)
    ON public.compute_facility_capacity_reservations TO ccp_facility_consumer_candidate;
