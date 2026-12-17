-- Candidate least-privilege reservation consumer identity.
-- This role may submit reservation rows only after the private permit claim
-- path is enabled. It cannot issue permits or read permit/claim internals.
-- The executor owns only the static permit functions; it is never granted
-- to a LOGIN. Neither the consumer nor the original writer can assume it.
CREATE ROLE ccp_facility_permit_executor_candidate
    NOLOGIN INHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;

CREATE ROLE ccp_facility_consumer_candidate
    NOLOGIN INHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;

GRANT ccp_facility_writer_candidate TO ccp_facility_permit_executor_candidate;
GRANT ccp_facility_writer_candidate TO ccp_facility_consumer_candidate;
GRANT USAGE ON SCHEMA public TO ccp_facility_consumer_candidate;
GRANT USAGE ON SCHEMA public TO ccp_facility_permit_executor_candidate;

-- Private reads and the single append are available only inside the executor.
-- claiming_xid is server-generated, never an input to the claim function.
GRANT SELECT ON public.compute_facility_reservation_permits,
    public.compute_facility_reservation_permit_claims TO ccp_facility_permit_executor_candidate;
GRANT INSERT (permit_id,allocation_id,claimed_at)
    ON public.compute_facility_reservation_permit_claims TO ccp_facility_permit_executor_candidate;
-- The accepted outbox event is locked by FOR SHARE. Only the executor
-- needs this UPDATE-column privilege; the existing lock-only guard denies
-- actual UPDATE, even before a claim has been recorded.
GRANT UPDATE (event_id) ON public.compute_outbox_events TO ccp_facility_permit_executor_candidate;
CREATE TRIGGER facility_writer_lock_only BEFORE UPDATE ON public.compute_outbox_events
    FOR EACH STATEMENT EXECUTE FUNCTION public.compute_facility_writer_lock_only();

GRANT EXECUTE ON FUNCTION public.compute_facility_lock_permit_authority(
    public.compute_facility_reservation_permits), public.compute_facility_lock_permit_signers(
    public.compute_facility_reservation_permits) TO ccp_facility_permit_executor_candidate;

-- Move every privileged permit entry point off the migration administrator.
-- The invoker-only authority helper is deliberately not exposed to callers.
ALTER FUNCTION public.compute_facility_claim_reservation_permit(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT)
    OWNER TO ccp_facility_permit_executor_candidate;
ALTER FUNCTION public.compute_facility_claim_reservation_permit(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) SECURITY DEFINER;
ALTER FUNCTION public.compute_facility_claim_reservation_permit(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) SET search_path = pg_catalog, pg_temp;
REVOKE ALL ON FUNCTION public.compute_facility_claim_reservation_permit(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.compute_facility_claim_reservation_permit(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) TO ccp_facility_consumer_candidate;

-- Read-only historical proof, not an alternative claim or write path.
ALTER FUNCTION public.compute_facility_replay_reservation_permit(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT)
    OWNER TO ccp_facility_permit_executor_candidate;
ALTER FUNCTION public.compute_facility_replay_reservation_permit(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) SECURITY DEFINER;
ALTER FUNCTION public.compute_facility_replay_reservation_permit(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) SET search_path = pg_catalog, pg_temp;
REVOKE ALL ON FUNCTION public.compute_facility_replay_reservation_permit(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.compute_facility_replay_reservation_permit(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) TO ccp_facility_consumer_candidate;

-- The live check is distinct from historical replay and never writes.
-- The common validator is accessible only through the executor.
ALTER FUNCTION public.compute_facility_validate_reservation_permit(TEXT)
    OWNER TO ccp_facility_permit_executor_candidate;
ALTER FUNCTION public.compute_facility_check_committed_reservation_permit(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) OWNER TO ccp_facility_permit_executor_candidate;
ALTER FUNCTION public.compute_facility_check_committed_reservation_permit(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) SECURITY DEFINER;
ALTER FUNCTION public.compute_facility_check_committed_reservation_permit(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) SET search_path = pg_catalog, pg_temp;
GRANT EXECUTE ON FUNCTION public.compute_facility_check_committed_reservation_permit(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) TO ccp_facility_consumer_candidate;

-- The verifier can append/replay an observation only through fixed SQL.
-- Neither verifier nor consumer gains raw access to the observation table.
GRANT SELECT ON public.compute_facility_reservation_permit_observations TO ccp_facility_permit_executor_candidate;
GRANT INSERT (permit_id,observed_at)
    ON public.compute_facility_reservation_permit_observations TO ccp_facility_permit_executor_candidate;
ALTER FUNCTION public.compute_facility_record_permit_observation(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) OWNER TO ccp_facility_permit_executor_candidate;
ALTER FUNCTION public.compute_facility_record_permit_observation(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) SECURITY DEFINER;
ALTER FUNCTION public.compute_facility_record_permit_observation(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) SET search_path = pg_catalog, pg_temp;
ALTER FUNCTION public.compute_facility_read_permit_observation(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) OWNER TO ccp_facility_permit_executor_candidate;
ALTER FUNCTION public.compute_facility_read_permit_observation(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) SECURITY DEFINER;
ALTER FUNCTION public.compute_facility_read_permit_observation(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) SET search_path = pg_catalog, pg_temp;
GRANT EXECUTE ON FUNCTION public.compute_facility_record_permit_observation(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT),
    public.compute_facility_read_permit_observation(
    TEXT,TEXT,TEXT,TEXT,TEXT,TEXT,BIGINT,TEXT,TEXT,TEXT,TEXT) TO ccp_facility_verifier_candidate;

ALTER FUNCTION public.compute_facility_permit_txn_guard() OWNER TO ccp_facility_permit_executor_candidate;
ALTER FUNCTION public.compute_facility_permit_row_fence() OWNER TO ccp_facility_permit_executor_candidate;
ALTER FUNCTION public.compute_facility_permit_row_fence() SECURITY DEFINER;
ALTER FUNCTION public.compute_facility_permit_row_fence() SET search_path = pg_catalog, pg_temp;
ALTER FUNCTION public.compute_facility_permit_commit_fence() OWNER TO ccp_facility_permit_executor_candidate;
ALTER FUNCTION public.compute_facility_permit_commit_fence() SECURITY DEFINER;
ALTER FUNCTION public.compute_facility_permit_commit_fence() SET search_path = pg_catalog, pg_temp;
REVOKE ALL ON FUNCTION public.compute_facility_permit_txn_guard(),
    public.compute_facility_permit_row_fence(), public.compute_facility_permit_commit_fence() FROM PUBLIC;

GRANT INSERT (allocation_id,workload_id,tenant_id,provider_id,desired_generation,create_operation_id,
    domain_id,kind,domain_revision,watts,evidence_digest,evidence_valid_until,
    qualification_evidence_type,qualification_revision,qualification_evidence_digest,qualification_valid_until,qualification_watts,
    topology_revision,topology_evidence_digest,topology_valid_until,topology_manifest_digest,
    telemetry_mode,telemetry_source_id,telemetry_key_digest,signed_request_digest,signed_approval_receipt,reserved_at)
    ON public.compute_facility_capacity_reservations TO ccp_facility_consumer_candidate;
