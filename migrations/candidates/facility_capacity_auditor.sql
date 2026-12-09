-- Isolated candidate, operator-only aggregate accounting projection.
-- A database administrator provisions a separate login and grants membership.
-- No tenant exposure, production grants, or direct trusted writer privileges.
CREATE ROLE ccp_facility_capacity_auditor_candidate
    NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
CREATE VIEW public.compute_facility_capacity_auditor_candidate AS
SELECT domain_id,kind,accounting_state,sum(watts) AS held_watts
FROM public.compute_facility_capacity_accounting
GROUP BY domain_id,kind,accounting_state;
REVOKE ALL ON public.compute_facility_capacity_auditor_candidate FROM PUBLIC;
REVOKE ALL ON public.compute_facility_capacity_accounting FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO ccp_facility_capacity_auditor_candidate;
GRANT SELECT ON public.compute_facility_capacity_auditor_candidate TO ccp_facility_capacity_auditor_candidate;
