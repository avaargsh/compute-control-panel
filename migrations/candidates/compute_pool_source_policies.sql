-- Candidate only. Use the existing Pool grant owner/reader roles.
-- Reuse the immutable key + append-only revocation pattern from 0028,
-- but do not accept DRA driver/collector keys as GPU inventory authority.
-- Administrators provision public keys independently of evidence content.
CREATE TABLE public.compute_pool_source_keys (
    signer_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    pool_id text NOT NULL,
    provider_id text NOT NULL,
    cluster_uid text NOT NULL,
    pool_revision bigint NOT NULL,
    topology_revision bigint NOT NULL CHECK (topology_revision>0),
    model_id text NOT NULL,
    gpu_id text NOT NULL,
    shape_id text NOT NULL,
    fabric_id text NOT NULL,
    source_role text NOT NULL CHECK (source_role IN ('INVENTORY','ALIASES','HEALTH','OCCUPANCY')),
    key_id text NOT NULL CHECK (length(key_id) BETWEEN 1 AND 256 AND btrim(key_id)=key_id),
    adapter_id text NOT NULL CHECK (length(adapter_id) BETWEEN 1 AND 256 AND btrim(adapter_id)=adapter_id),
    public_key bytea NOT NULL UNIQUE CHECK (octet_length(public_key)=32),
    valid_from timestamptz NOT NULL CHECK (isfinite(valid_from)),
    valid_until timestamptz NOT NULL CHECK (isfinite(valid_until)),
    maximum_age_seconds integer NOT NULL CHECK (maximum_age_seconds BETWEEN 1 AND 3600),
    CHECK (valid_until>valid_from),
    FOREIGN KEY (tenant_id,pool_id,pool_revision,provider_id)
        REFERENCES public.compute_pool_provider_revision_routes(tenant_id,pool_id,pool_revision,provider_id),
    UNIQUE (tenant_id,project_id,pool_id,provider_id,cluster_uid,pool_revision,topology_revision,
            model_id,gpu_id,shape_id,fabric_id,source_role,key_id)
);
CREATE TABLE public.compute_pool_source_revocations (
    signer_id bigint PRIMARY KEY REFERENCES public.compute_pool_source_keys(signer_id),
    reason text NOT NULL CHECK (length(reason) BETWEEN 1 AND 256 AND btrim(reason)=reason),
    revoked_at timestamptz NOT NULL DEFAULT pg_catalog.clock_timestamp() CHECK (isfinite(revoked_at))
);
CREATE TRIGGER compute_pool_source_keys_no_mutation
BEFORE UPDATE OR DELETE ON public.compute_pool_source_keys
FOR EACH ROW EXECUTE FUNCTION public.compute_versioned_resource_ref_immutable();
CREATE TRIGGER compute_pool_source_keys_no_truncate
BEFORE TRUNCATE ON public.compute_pool_source_keys
FOR EACH STATEMENT EXECUTE FUNCTION public.compute_versioned_resource_ref_immutable();
CREATE TRIGGER compute_pool_source_revocations_no_mutation
BEFORE UPDATE OR DELETE ON public.compute_pool_source_revocations
FOR EACH ROW EXECUTE FUNCTION public.compute_versioned_resource_ref_immutable();
CREATE TRIGGER compute_pool_source_revocations_no_truncate
BEFORE TRUNCATE ON public.compute_pool_source_revocations
FOR EACH STATEMENT EXECUTE FUNCTION public.compute_versioned_resource_ref_immutable();
ALTER TABLE public.compute_pool_source_keys ENABLE ALWAYS TRIGGER compute_pool_source_keys_no_mutation;
ALTER TABLE public.compute_pool_source_keys ENABLE ALWAYS TRIGGER compute_pool_source_keys_no_truncate;
ALTER TABLE public.compute_pool_source_revocations ENABLE ALWAYS TRIGGER compute_pool_source_revocations_no_mutation;
ALTER TABLE public.compute_pool_source_revocations ENABLE ALWAYS TRIGGER compute_pool_source_revocations_no_truncate;
REVOKE ALL ON public.compute_pool_source_keys,public.compute_pool_source_revocations FROM PUBLIC;
GRANT SELECT ON public.compute_pool_source_keys,public.compute_pool_source_revocations TO ccp_pool_grant_owner;

-- The authorized request selects a fixed grant. The restricted query returns
-- current eligible keys only; Go rejects missing/overlapping roles. A key
-- revocation invalidates every subsequent read regardless of evidence age.
CREATE FUNCTION public.compute_pool_source_authority(
    p_subject text,p_tenant text,p_project text,p_pool text,p_provider text,p_cluster_uid text,
    p_model text,p_gpu text,p_shape text,p_fabric text,p_grant_id text
) RETURNS TABLE (
    grant_id text,project_version bigint,pool_version bigint,provider_version bigint,
    pool_revision bigint,topology_revision bigint,cluster_scope text,
    observed_at timestamptz,expires_at timestamptz,service_name text,
    source_role text,key_id text,adapter_id text,public_key bytea,
    valid_from timestamptz,valid_until timestamptz,maximum_age_seconds integer
) LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog,pg_temp
AS $authority$
    SELECT a.grant_id,a.project_version,a.pool_version,a.provider_version,
           a.pool_revision,a.topology_revision,a.cluster_scope,a.observed_at,a.expires_at,a.service_name,
           k.source_role,k.key_id,k.adapter_id,k.public_key,k.valid_from,k.valid_until,k.maximum_age_seconds
    FROM public.compute_pool_read_authority(p_subject,p_tenant,p_project,p_pool,p_provider,p_cluster_uid,
             p_model,p_gpu,p_shape,p_fabric) a
    JOIN public.compute_pool_source_keys k
      ON k.tenant_id=p_tenant AND k.project_id=p_project AND k.pool_id=p_pool
      AND k.provider_id=p_provider AND k.cluster_uid=p_cluster_uid
      AND k.pool_revision=a.pool_revision AND k.topology_revision=a.topology_revision
      AND k.model_id=p_model AND k.gpu_id=p_gpu AND k.shape_id=p_shape AND k.fabric_id=p_fabric
    WHERE a.grant_id=p_grant_id AND k.valid_from<=a.observed_at AND k.valid_until>a.observed_at
      AND NOT EXISTS (SELECT 1 FROM public.compute_pool_source_revocations r WHERE r.signer_id=k.signer_id)
$authority$;
REVOKE ALL ON FUNCTION public.compute_pool_source_authority(text,text,text,text,text,text,text,text,text,text,text) FROM PUBLIC;
GRANT CREATE ON SCHEMA public TO ccp_pool_grant_owner;
ALTER FUNCTION public.compute_pool_source_authority(text,text,text,text,text,text,text,text,text,text,text) OWNER TO ccp_pool_grant_owner;
REVOKE CREATE ON SCHEMA public FROM ccp_pool_grant_owner;
GRANT EXECUTE ON FUNCTION public.compute_pool_source_authority(text,text,text,text,text,text,text,text,text,text,text) TO ccp_pool_grant_reader;
