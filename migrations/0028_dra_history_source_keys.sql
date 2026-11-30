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
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = 'ccp_dra_history_reader') THEN
        CREATE ROLE ccp_dra_history_reader NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    ELSE
        RAISE EXCEPTION 'ccp_dra_history_reader already exists; verify independent provisioning';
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
