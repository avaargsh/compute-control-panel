-- Candidate DBA bootstrap, run ONCE per PostgreSQL cluster in a transaction.
-- Do not run as part of a database-local migration. Existing roles are not
-- altered or adopted automatically; DBA must inspect pre-existing identities.
-- Serialize provisioning administratively; no production login is created.
CREATE ROLE ccp_pool_grant_owner NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
CREATE ROLE ccp_pool_grant_reader NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
