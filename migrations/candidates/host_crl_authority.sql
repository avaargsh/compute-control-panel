-- Candidate only; do not install through the numbered migration runner.
-- Dedicated trusted publisher; untrusted clients MUST NOT have this role.
-- The Go publication layer validates signatures and monotonic CRL history.
-- PostgreSQL enforces singleton CAS, payload integrity and transaction isolation.
-- Whole-database restore/DBA rollback remains outside this trust boundary.
CREATE ROLE ccp_host_crl_owner NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
CREATE ROLE ccp_host_crl_publisher NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
CREATE ROLE ccp_host_crl_reader NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
CREATE SCHEMA ccp_host_crl AUTHORIZATION ccp_host_crl_owner;
REVOKE ALL ON SCHEMA ccp_host_crl FROM PUBLIC;
GRANT USAGE ON SCHEMA ccp_host_crl TO ccp_host_crl_publisher, ccp_host_crl_reader;

CREATE TABLE ccp_host_crl.checkpoint (
    id smallint PRIMARY KEY CHECK (id=1),
    revision bigint NOT NULL CHECK (revision>0),
    digest bytea NOT NULL CHECK (pg_catalog.octet_length(digest)=32),
    payload bytea NOT NULL CHECK (pg_catalog.octet_length(payload) BETWEEN 1 AND 8388736),
    CHECK (digest=pg_catalog.sha256(payload))
);
ALTER TABLE ccp_host_crl.checkpoint OWNER TO ccp_host_crl_owner;
REVOKE ALL ON TABLE ccp_host_crl.checkpoint FROM PUBLIC, ccp_host_crl_publisher, ccp_host_crl_reader;

-- No automatic INSERT or initial anchor: a DBA must explicitly provision a
-- separately authenticated checkpoint before any publisher can operate.
CREATE FUNCTION ccp_host_crl.load_checkpoint()
RETURNS TABLE (revision bigint,digest bytea,payload bytea)
LANGUAGE sql SECURITY DEFINER
SET search_path=pg_catalog,pg_temp
AS $load$
    SELECT c.revision,c.digest,c.payload FROM ccp_host_crl.checkpoint c WHERE c.id=1
$load$;

CREATE FUNCTION ccp_host_crl.compare_and_swap(
    expected_revision bigint, expected_digest bytea,
    next_revision bigint, next_digest bytea, next_payload bytea
) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER STRICT
SET search_path=pg_catalog,pg_temp
AS $cas$
BEGIN
    IF expected_revision<=0 OR expected_revision=9223372036854775807
       OR pg_catalog.octet_length(expected_digest)<>32
       OR pg_catalog.octet_length(next_digest)<>32
       OR pg_catalog.octet_length(next_payload) NOT BETWEEN 1 AND 8388736
       OR next_digest=expected_digest
       OR next_digest<>pg_catalog.sha256(next_payload) THEN
        RETURN false;
    END IF;
    IF next_revision<>expected_revision+1 THEN
        RETURN false;
    END IF;
    UPDATE ccp_host_crl.checkpoint c
       SET revision=next_revision,digest=next_digest,payload=next_payload
     WHERE c.id=1 AND c.revision=expected_revision AND c.digest=expected_digest;
    RETURN FOUND;
END;
$cas$;

ALTER FUNCTION ccp_host_crl.load_checkpoint() OWNER TO ccp_host_crl_owner;
ALTER FUNCTION ccp_host_crl.compare_and_swap(bigint,bytea,bigint,bytea,bytea) OWNER TO ccp_host_crl_owner;
REVOKE ALL ON FUNCTION ccp_host_crl.load_checkpoint() FROM PUBLIC;
REVOKE ALL ON FUNCTION ccp_host_crl.compare_and_swap(bigint,bytea,bigint,bytea,bytea) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION ccp_host_crl.load_checkpoint() TO ccp_host_crl_publisher, ccp_host_crl_reader;
REVOKE ALL ON FUNCTION ccp_host_crl.compare_and_swap(bigint,bytea,bigint,bytea,bytea) FROM ccp_host_crl_reader;
GRANT EXECUTE ON FUNCTION ccp_host_crl.compare_and_swap(bigint,bytea,bigint,bytea,bytea) TO ccp_host_crl_publisher;

COMMENT ON SCHEMA ccp_host_crl IS 'Candidate trusted CRL publication store; no runtime installation, credentials or independent rollback-resistant anchor.';
