-- Disposable ccp_quota_ci only, never on a deployed database.
\set ON_ERROR_STOP on
BEGIN;
DO $check$ BEGIN
    IF current_database() <> 'ccp_quota_ci' THEN RAISE EXCEPTION 'expected disposable ccp_quota_ci'; END IF;
END; $check$;
\ir ../../candidates/versioned_compute_resources.sql
\ir ../../candidates/compute_pool_roles.sql
\ir ../../candidates/compute_pool_read_grants.sql
\ir versioned_pool_grant_seed.sql
\ir ../../candidates/compute_quota_binding_roles.sql
\ir ../../candidates/compute_quota_binding.sql
\ir quota_binding_seed.sql
CREATE ROLE ccp_quota_ci_reader LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
GRANT ccp_quota_binding_reader TO ccp_quota_ci_reader WITH INHERIT TRUE, SET FALSE, ADMIN FALSE;
COMMIT;
