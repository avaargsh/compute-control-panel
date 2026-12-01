-- DBA-imported signed historical evidence; no runtime signing/write grant.
-- The exact DELETE identity is an index key, not evidence of release.
-- Readers MUST independently recompute the content digest and verify the
-- signature and live source registry. Never backfill synthetic attestations.
CREATE TABLE public.dra_history_attestations (
    tenant_id TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    cluster_id TEXT NOT NULL,
    namespace TEXT NOT NULL,
    delete_operation_id TEXT NOT NULL CHECK (delete_operation_id <> '' AND delete_operation_id = pg_catalog.btrim(delete_operation_id)),
    source_role TEXT NOT NULL CHECK (source_role IN ('COLLECTOR', 'PROVIDER_OBSERVER')),
    source_id TEXT NOT NULL,
    key_id TEXT NOT NULL,
    content_digest TEXT NOT NULL CHECK (content_digest ~ '^sha256:[0-9a-f]{64}$'),
    observed_at TIMESTAMPTZ NOT NULL CHECK (pg_catalog.isfinite(observed_at)),
    signature BYTEA NOT NULL CHECK (pg_catalog.octet_length(signature) = 64),
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT pg_catalog.clock_timestamp(),
    PRIMARY KEY (tenant_id, provider_id, cluster_id, namespace, delete_operation_id, source_role),
    FOREIGN KEY (tenant_id, provider_id, cluster_id, namespace, source_role, source_id, key_id)
      REFERENCES public.dra_history_source_keys (tenant_id, provider_id, cluster_id, namespace, source_role, source_id, key_id)
);

CREATE TRIGGER dra_history_attestations_no_rewrite
BEFORE UPDATE OR DELETE ON public.dra_history_attestations
FOR EACH ROW EXECUTE FUNCTION public.dra_unprepare_receipt_journal_guard();
CREATE TRIGGER dra_history_attestations_no_truncate
BEFORE TRUNCATE ON public.dra_history_attestations
FOR EACH STATEMENT EXECUTE FUNCTION public.dra_unprepare_receipt_journal_guard();
ALTER TABLE public.dra_history_attestations ENABLE ALWAYS TRIGGER dra_history_attestations_no_rewrite;
ALTER TABLE public.dra_history_attestations ENABLE ALWAYS TRIGGER dra_history_attestations_no_truncate;

REVOKE ALL ON public.dra_history_attestations FROM PUBLIC;
GRANT SELECT ON public.dra_history_attestations TO ccp_dra_history_reader;

COMMENT ON TABLE public.dra_history_attestations IS
    'Immutable signed historical evidence, one statement per source role and exact scoped DELETE. Not a release authorization.';
