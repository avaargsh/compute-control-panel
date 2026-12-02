-- Candidate only. A host's enrollment is not permission for a consumer
-- Project to observe it. Bind explicit routes to the immutable Pool grant.
CREATE TABLE public.compute_pool_grant_host_routes (
    grant_id text NOT NULL REFERENCES public.compute_pool_read_grants(grant_id),
    host_id text NOT NULL REFERENCES public.compute_host_identity_bindings(host_id),
    node_name text NOT NULL CHECK (length(node_name) BETWEEN 1 AND 253 AND btrim(node_name)=node_name),
    PRIMARY KEY (grant_id,host_id)
);
CREATE TABLE public.compute_pool_grant_host_revocations (
    grant_id text NOT NULL,
    host_id text NOT NULL,
    reason text NOT NULL CHECK (length(reason) BETWEEN 1 AND 256 AND btrim(reason)=reason),
    revoked_at timestamptz NOT NULL DEFAULT pg_catalog.clock_timestamp() CHECK (isfinite(revoked_at)),
    PRIMARY KEY (grant_id,host_id),
    FOREIGN KEY (grant_id,host_id) REFERENCES public.compute_pool_grant_host_routes(grant_id,host_id)
);
CREATE TRIGGER compute_pool_host_routes_immutable BEFORE UPDATE OR DELETE ON public.compute_pool_grant_host_routes
FOR EACH ROW EXECUTE FUNCTION public.compute_versioned_resource_ref_immutable();
CREATE TRIGGER compute_pool_host_routes_no_truncate BEFORE TRUNCATE ON public.compute_pool_grant_host_routes
FOR EACH STATEMENT EXECUTE FUNCTION public.compute_versioned_resource_ref_immutable();
CREATE TRIGGER compute_pool_host_revocations_immutable BEFORE UPDATE OR DELETE ON public.compute_pool_grant_host_revocations
FOR EACH ROW EXECUTE FUNCTION public.compute_versioned_resource_ref_immutable();
CREATE TRIGGER compute_pool_host_revocations_no_truncate BEFORE TRUNCATE ON public.compute_pool_grant_host_revocations
FOR EACH STATEMENT EXECUTE FUNCTION public.compute_versioned_resource_ref_immutable();
ALTER TABLE public.compute_pool_grant_host_routes ENABLE ALWAYS TRIGGER compute_pool_host_routes_immutable;
ALTER TABLE public.compute_pool_grant_host_routes ENABLE ALWAYS TRIGGER compute_pool_host_routes_no_truncate;
ALTER TABLE public.compute_pool_grant_host_revocations ENABLE ALWAYS TRIGGER compute_pool_host_revocations_immutable;
ALTER TABLE public.compute_pool_grant_host_revocations ENABLE ALWAYS TRIGGER compute_pool_host_revocations_no_truncate;
REVOKE ALL ON public.compute_pool_grant_host_routes,public.compute_pool_grant_host_revocations FROM PUBLIC;
GRANT SELECT ON public.compute_pool_grant_host_routes,public.compute_pool_grant_host_revocations TO ccp_pool_grant_owner;
GRANT SELECT (host_id,provider_id,cluster_scope,node_uid,subject) ON public.compute_host_identity_bindings TO ccp_pool_grant_owner;
CREATE FUNCTION public.compute_pool_host_routes(
    p_subject text,p_tenant text,p_project text,p_pool text,p_provider text,p_cluster_uid text,
    p_model text,p_gpu text,p_shape text,p_fabric text,p_grant_id text
) RETURNS TABLE (host_id text,provider_id text,cluster_scope text,node_uid text,subject text,node_name text)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog,pg_temp
AS $routes$
    SELECT b.host_id,b.provider_id,b.cluster_scope,b.node_uid,b.subject,h.node_name
    FROM public.compute_pool_read_authority(p_subject,p_tenant,p_project,p_pool,p_provider,p_cluster_uid,
             p_model,p_gpu,p_shape,p_fabric) a
    JOIN public.compute_pool_grant_host_routes h ON h.grant_id=a.grant_id
    JOIN public.compute_host_identity_bindings b ON b.host_id=h.host_id
    WHERE a.grant_id=p_grant_id
      AND NOT EXISTS (SELECT 1 FROM public.compute_pool_grant_host_revocations r
                      WHERE r.grant_id=h.grant_id AND r.host_id=h.host_id)
    ORDER BY b.host_id COLLATE "C"
    LIMIT 257
$routes$;
REVOKE ALL ON FUNCTION public.compute_pool_host_routes(text,text,text,text,text,text,text,text,text,text,text) FROM PUBLIC;
GRANT CREATE ON SCHEMA public TO ccp_pool_grant_owner;
ALTER FUNCTION public.compute_pool_host_routes(text,text,text,text,text,text,text,text,text,text,text) OWNER TO ccp_pool_grant_owner;
REVOKE CREATE ON SCHEMA public FROM ccp_pool_grant_owner;
GRANT EXECUTE ON FUNCTION public.compute_pool_host_routes(text,text,text,text,text,text,text,text,text,text,text) TO ccp_pool_grant_reader;
