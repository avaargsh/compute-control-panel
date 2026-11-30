-- Independent historical Collector / Provider Observer trust registry.
-- DBA provisions public keys out of band. No key, signer or login is seeded.
-- Read-only role is intentionally separate from the DRA Driver receipt role.
-- A later journal transaction must independently fence authorization changes.

CREATE TABLE public.dra_history_source_keys (
    tenant_id TEXT NOT NULL CHECK (tenant_id <> '' AND tenant_id = pg_catalog.btrim(tenant_id)),
    provider_id TEXT NOT NULL CHECK (provider_id <> '' AND provider_id = pg_catalog.btrim(provider_id)),
    cluster_id TEXT NOT NULL CHECK (cluster_id <> '' AND cluster_id = pg_catalog.btrim(cluster_id)),
    namespace TEXT NOT NULL CHECK (namespace <> '' AND namespace = pg_catalog.btrim(namespace)),
    source_role TEXT NOT NULL CHECK (source_role IN ('COLLECTOR', 'PROVIDER_OBSERVER')),
    source_id TEXT NOT NULL CHECK (source_id <> '' AND source_id = pg_catalog.btrim(source_id)),
    key_id TEXT NOT NULL CHECK (key_id <> '' AND key_id = pg_catalog.btrim(key_id)),
    public_key BYTEA NOT NULL CHECK (pg_catalog.octet_length(public_key) = 32),
    valid_from TIMESTAMPTZ NOT NULL CHECK (pg_catalog.isfinite(valid_from)),
    valid_until TIMESTAMPTZ NOT NULL CHECK (pg_catalog.isfinite(valid_until)),
    CHECK (valid_until > valid_from),
    PRIMARY KEY (tenant_id, provider_id, cluster_id, namespace, source_role, source_id, key_id),
    UNIQUE (public_key)
);

CREATE TABLE public.dra_history_source_revocations (
    tenant_id TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    cluster_id TEXT NOT NULL,
    namespace TEXT NOT NULL,
    source_role TEXT NOT NULL,
    source_id TEXT NOT NULL,
    key_id TEXT NOT NULL,
    reason TEXT NOT NULL CHECK (reason <> '' AND reason = pg_catalog.btrim(reason)),
    revoked_at TIMESTAMPTZ NOT NULL DEFAULT pg_catalog.clock_timestamp(),
    PRIMARY KEY (tenant_id, provider_id, cluster_id, namespace, source_role, source_id, key_id),
    FOREIGN KEY (tenant_id, provider_id, cluster_id, namespace, source_role, source_id, key_id)
      REFERENCES public.dra_history_source_keys (tenant_id, provider_id, cluster_id, namespace, source_role, source_id, key_id)
);

CREATE TRIGGER dra_history_keys_no_rewrite
BEFORE UPDATE OR DELETE ON public.dra_history_source_keys
FOR EACH ROW EXECUTE FUNCTION public.dra_unprepare_receipt_journal_guard();
CREATE TRIGGER dra_history_keys_no_truncate
BEFORE TRUNCATE ON public.dra_history_source_keys
FOR EACH STATEMENT EXECUTE FUNCTION public.dra_unprepare_receipt_journal_guard();
CREATE TRIGGER dra_history_revocations_no_rewrite
BEFORE UPDATE OR DELETE ON public.dra_history_source_revocations
FOR EACH ROW EXECUTE FUNCTION public.dra_unprepare_receipt_journal_guard();
CREATE TRIGGER dra_history_revocations_no_truncate
BEFORE TRUNCATE ON public.dra_history_source_revocations
FOR EACH STATEMENT EXECUTE FUNCTION public.dra_unprepare_receipt_journal_guard();

ALTER TABLE public.dra_history_source_keys ENABLE ALWAYS TRIGGER dra_history_keys_no_rewrite;
ALTER TABLE public.dra_history_source_keys ENABLE ALWAYS TRIGGER dra_history_keys_no_truncate;
ALTER TABLE public.dra_history_source_revocations ENABLE ALWAYS TRIGGER dra_history_revocations_no_rewrite;
ALTER TABLE public.dra_history_source_revocations ENABLE ALWAYS TRIGGER dra_history_revocations_no_truncate;

DO $$
DECLARE
    reader_oid pg_catalog.oid;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = 'ccp_dra_history_reader') THEN
        CREATE ROLE ccp_dra_history_reader NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    -- Roles are cluster-wide. Permit an existing clean NOLOGIN group when
    -- migrating another database; never repair a broader role silently.
    SELECT oid INTO reader_oid FROM pg_catalog.pg_roles
    WHERE rolname = 'ccp_dra_history_reader'
      AND NOT rolcanlogin AND NOT rolsuper AND NOT rolinherit
      AND NOT rolcreatedb AND NOT rolcreaterole
      AND NOT rolreplication AND NOT rolbypassrls;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'ccp_dra_history_reader must be a restricted NOLOGIN role';
    END IF;
    IF EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members WHERE member = reader_oid)
       OR EXISTS (SELECT 1 FROM pg_catalog.pg_database WHERE datdba = reader_oid)
       OR EXISTS (SELECT 1 FROM pg_catalog.pg_namespace WHERE nspowner = reader_oid)
       OR EXISTS (SELECT 1 FROM pg_catalog.pg_class WHERE relowner = reader_oid)
       OR EXISTS (SELECT 1 FROM pg_catalog.pg_proc WHERE proowner = reader_oid)
       OR pg_catalog.has_database_privilege(reader_oid, pg_catalog.current_database(), 'CREATE')
       OR pg_catalog.has_schema_privilege(reader_oid, 'public', 'CREATE')
       OR pg_catalog.has_parameter_privilege(reader_oid, 'session_replication_role', 'SET')
       OR pg_catalog.has_parameter_privilege(reader_oid, 'session_replication_role', 'ALTER SYSTEM') THEN
        RAISE EXCEPTION 'ccp_dra_history_reader has unrelated authority';
    END IF;
    IF EXISTS (
        SELECT 1 FROM pg_catalog.pg_class c
        JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
          AND (
            pg_catalog.has_table_privilege(reader_oid, c.oid, 'SELECT')
            OR pg_catalog.has_table_privilege(reader_oid, c.oid, 'INSERT')
            OR pg_catalog.has_table_privilege(reader_oid, c.oid, 'UPDATE')
            OR pg_catalog.has_table_privilege(reader_oid, c.oid, 'DELETE')
            OR pg_catalog.has_table_privilege(reader_oid, c.oid, 'TRUNCATE')
            OR pg_catalog.has_table_privilege(reader_oid, c.oid, 'REFERENCES')
            OR pg_catalog.has_table_privilege(reader_oid, c.oid, 'TRIGGER')
            OR pg_catalog.has_any_column_privilege(reader_oid, c.oid, 'SELECT,INSERT,UPDATE,REFERENCES')
          )
    ) THEN
        RAISE EXCEPTION 'ccp_dra_history_reader already has public relation privileges';
    END IF;
END
$$;

REVOKE ALL ON public.dra_history_source_keys, public.dra_history_source_revocations FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO ccp_dra_history_reader;
GRANT SELECT ON public.dra_history_source_keys, public.dra_history_source_revocations TO ccp_dra_history_reader;
COMMENT ON TABLE public.dra_history_source_keys IS
    'DBA-provisioned scoped historical evidence keys; not DRA driver keys or release authority.';
COMMENT ON TABLE public.dra_history_source_revocations IS
    'Append-only revocation; any matching revocation invalidates subsequent historical verification.';
