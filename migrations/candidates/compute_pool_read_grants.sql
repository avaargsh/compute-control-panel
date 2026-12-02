-- Candidate only, applied after versioned_compute_resources.sql in disposable
-- tests. No numbered migration, login provisioning or production grants.
-- An administrator must independently establish the physical cluster mapping.
-- Database-local install. Cluster-global roles must be independently
-- provisioned before installation; never create or repair roles here.
DO $pool_role_preflight$
BEGIN
    IF (SELECT count(*) FROM pg_catalog.pg_roles r
        WHERE r.rolname IN ('ccp_pool_grant_owner','ccp_pool_grant_reader')
          AND NOT (r.rolcanlogin OR r.rolinherit OR r.rolsuper OR r.rolcreatedb
                   OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls)
          AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m WHERE m.member=r.oid)
          AND NOT pg_catalog.has_database_privilege(r.oid,pg_catalog.current_database(),'CREATE')
          AND NOT pg_catalog.has_schema_privilege(r.oid,'public','CREATE')) <> 2
       OR EXISTS (
          SELECT 1 FROM pg_catalog.pg_auth_members m
          JOIN pg_catalog.pg_roles r ON r.oid=m.roleid
          WHERE r.rolname='ccp_pool_grant_owner'
       )
       OR EXISTS (
          SELECT 1 FROM pg_catalog.pg_auth_members m
          JOIN pg_catalog.pg_roles r ON r.oid=m.roleid
          JOIN pg_catalog.pg_roles member ON member.oid=m.member
          WHERE r.rolname='ccp_pool_grant_reader'
            AND (m.admin_option OR m.set_option OR NOT m.inherit_option
                 OR NOT member.rolcanlogin OR member.rolsuper OR member.rolinherit
                 OR member.rolcreatedb OR member.rolcreaterole
                 OR member.rolreplication OR member.rolbypassrls)
       ) THEN
        RAISE EXCEPTION 'pool role preflight: restricted roles missing or unsafe';
    END IF;
END;
$pool_role_preflight$;

CREATE TABLE public.compute_pool_provider_revision_routes (
    tenant_id text NOT NULL,
    pool_id text NOT NULL,
    pool_revision bigint NOT NULL,
    provider_id text NOT NULL REFERENCES public.compute_providers(provider_id),
    cluster_scope text NOT NULL CHECK (length(cluster_scope) BETWEEN 1 AND 256 AND btrim(cluster_scope)=cluster_scope),
    cluster_uid text NOT NULL CHECK (length(cluster_uid) BETWEEN 1 AND 256 AND btrim(cluster_uid)=cluster_uid),
    topology_revision bigint NOT NULL CHECK (topology_revision > 0),
    PRIMARY KEY (tenant_id,pool_id,pool_revision,provider_id),
    FOREIGN KEY (tenant_id,pool_id,pool_revision)
        REFERENCES public.compute_pool_revisions(tenant_id,pool_id,revision)
);

CREATE TABLE public.compute_pool_read_grants (
    grant_id text PRIMARY KEY CHECK (length(grant_id) BETWEEN 1 AND 128 AND btrim(grant_id)=grant_id),
    subject text NOT NULL,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    project_revision bigint NOT NULL,
    pool_id text NOT NULL,
    pool_revision bigint NOT NULL,
    provider_id text NOT NULL,
    model_id text NOT NULL CHECK (length(model_id) BETWEEN 1 AND 256 AND btrim(model_id)=model_id),
    gpu_id text NOT NULL CHECK (length(gpu_id) BETWEEN 1 AND 256 AND btrim(gpu_id)=gpu_id),
    shape_id text NOT NULL CHECK (length(shape_id) BETWEEN 1 AND 256 AND btrim(shape_id)=shape_id),
    fabric_id text NOT NULL CHECK (length(fabric_id) BETWEEN 1 AND 256 AND btrim(fabric_id)=fabric_id),
    not_before timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    CHECK (isfinite(not_before) AND isfinite(expires_at) AND not_before < expires_at),
    CHECK (revoked_at IS NULL OR isfinite(revoked_at)),
    FOREIGN KEY (subject,tenant_id) REFERENCES public.compute_service_identities(spiffe_id,tenant_id),
    FOREIGN KEY (subject,project_id) REFERENCES public.compute_service_project_grants(spiffe_id,project_id),
    FOREIGN KEY (tenant_id,project_id,project_revision,pool_id)
        REFERENCES public.compute_project_pool_revision_refs(tenant_id,project_id,project_revision,pool_id),
    FOREIGN KEY (tenant_id,pool_id,pool_revision,provider_id)
        REFERENCES public.compute_pool_provider_revision_routes(tenant_id,pool_id,pool_revision,provider_id)
);
CREATE UNIQUE INDEX compute_pool_read_grants_one_unrevoked
ON public.compute_pool_read_grants(subject,tenant_id,project_id,pool_id,provider_id,model_id,gpu_id,shape_id,fabric_id)
WHERE revoked_at IS NULL;

CREATE FUNCTION public.compute_pool_read_grant_guard()
RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,pg_temp
AS $guard$
BEGIN
    IF TG_OP='INSERT' THEN
        IF NEW.revoked_at IS NULL THEN RETURN NEW; END IF;
    ELSIF TG_OP='UPDATE' THEN
        IF OLD.revoked_at IS NULL AND NEW.revoked_at IS NOT NULL
           AND NEW.revoked_at <= pg_catalog.clock_timestamp()
           AND (to_jsonb(NEW)-'revoked_at')=(to_jsonb(OLD)-'revoked_at') THEN
            RETURN NEW;
        END IF;
    END IF;
    RAISE EXCEPTION 'pool grant mutation rejected' USING ERRCODE='55000';
END;
$guard$;
CREATE TRIGGER compute_pool_read_grant_guard
BEFORE INSERT OR UPDATE OR DELETE ON public.compute_pool_read_grants
FOR EACH ROW EXECUTE FUNCTION public.compute_pool_read_grant_guard();
CREATE TRIGGER compute_pool_read_grants_no_truncate BEFORE TRUNCATE ON public.compute_pool_read_grants
FOR EACH STATEMENT EXECUTE FUNCTION public.compute_versioned_resource_ref_immutable();
CREATE TRIGGER compute_pool_provider_routes_immutable BEFORE UPDATE OR DELETE ON public.compute_pool_provider_revision_routes
FOR EACH ROW EXECUTE FUNCTION public.compute_versioned_resource_ref_immutable();
CREATE TRIGGER compute_pool_provider_routes_no_truncate BEFORE TRUNCATE ON public.compute_pool_provider_revision_routes
FOR EACH STATEMENT EXECUTE FUNCTION public.compute_versioned_resource_ref_immutable();

-- The read role is a service-side trust boundary, not a tenant-facing login.
-- Its caller must independently authenticate the supplied SPIFFE subject.
-- This snapshot is an authorization prerequisite only: signer policies and
-- host receipts are separate, and no device capacity is granted by it.
GRANT USAGE ON SCHEMA public TO ccp_pool_grant_owner,ccp_pool_grant_reader;
GRANT SELECT ON public.compute_pool_read_grants,public.compute_pool_provider_revision_routes,
    public.compute_service_identities,public.compute_service_project_grants,
    public.compute_projects,public.compute_pools,public.compute_project_pool_revision_refs,
    public.compute_project_revisions,public.compute_pool_revisions,public.compute_providers TO ccp_pool_grant_owner;
REVOKE ALL ON public.compute_pool_read_grants,public.compute_pool_provider_revision_routes FROM PUBLIC;

CREATE FUNCTION public.compute_pool_read_authority(
    p_subject text,p_tenant text,p_project text,p_pool text,p_provider text,p_cluster_uid text,
    p_model text,p_gpu text,p_shape text,p_fabric text
) RETURNS TABLE (
    grant_id text,project_version bigint,pool_version bigint,provider_version bigint,
    pool_revision bigint,topology_revision bigint,cluster_scope text,
    observed_at timestamptz,expires_at timestamptz,service_name text
) LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog,pg_temp
AS $authority$
    SELECT g.grant_id,j.version,p.version,v.version,g.pool_revision,r.topology_revision,r.cluster_scope,
           c.at,LEAST(g.expires_at,i.expires_at,s.expires_at),i.service_name
    FROM public.compute_pool_read_grants g
    JOIN public.compute_service_identities i ON i.spiffe_id=g.subject AND i.tenant_id=g.tenant_id
    JOIN public.compute_service_project_grants s ON s.spiffe_id=g.subject AND s.tenant_id=g.tenant_id AND s.project_id=g.project_id
    JOIN public.compute_projects j ON j.tenant_id=g.tenant_id AND j.project_id=g.project_id
         AND j.current_revision=g.project_revision AND j.state='ACTIVE'
    JOIN public.compute_pools p ON p.tenant_id=g.tenant_id AND p.pool_id=g.pool_id
         AND p.current_revision=g.pool_revision AND p.state='ACTIVE'
    JOIN public.compute_project_revisions jr ON jr.tenant_id=j.tenant_id AND jr.project_id=j.project_id
         AND jr.revision=j.current_revision AND jr.sealed
    JOIN public.compute_pool_revisions pr ON pr.tenant_id=p.tenant_id AND pr.pool_id=p.pool_id
         AND pr.revision=p.current_revision AND pr.sealed
    JOIN public.compute_project_pool_revision_refs e ON e.tenant_id=g.tenant_id AND e.project_id=g.project_id
         AND e.project_revision=g.project_revision AND e.pool_id=g.pool_id AND e.pool_revision=g.pool_revision
    JOIN public.compute_pool_provider_revision_routes r ON r.tenant_id=g.tenant_id AND r.pool_id=g.pool_id
         AND r.pool_revision=g.pool_revision AND r.provider_id=g.provider_id
    JOIN public.compute_providers v ON v.provider_id=r.provider_id AND v.cluster_scope=r.cluster_scope AND v.state='REGISTERED'
    CROSS JOIN (SELECT pg_catalog.statement_timestamp() AS at) c
    WHERE g.subject=p_subject AND g.tenant_id=p_tenant AND g.project_id=p_project
      AND g.pool_id=p_pool AND g.provider_id=p_provider AND r.cluster_uid=p_cluster_uid
      AND g.model_id=p_model AND g.gpu_id=p_gpu AND g.shape_id=p_shape AND g.fabric_id=p_fabric
      AND g.revoked_at IS NULL AND g.not_before<=c.at AND g.expires_at>c.at
      AND i.status='ACTIVE' AND i.not_before<=c.at AND (i.expires_at IS NULL OR i.expires_at>c.at)
      AND s.status='ACTIVE' AND s.not_before<=c.at AND (s.expires_at IS NULL OR s.expires_at>c.at)
$authority$;
REVOKE ALL ON FUNCTION public.compute_pool_read_authority(text,text,text,text,text,text,text,text,text,text) FROM PUBLIC;
GRANT CREATE ON SCHEMA public TO ccp_pool_grant_owner;
ALTER FUNCTION public.compute_pool_read_authority(text,text,text,text,text,text,text,text,text,text) OWNER TO ccp_pool_grant_owner;
REVOKE CREATE ON SCHEMA public FROM ccp_pool_grant_owner;
GRANT EXECUTE ON FUNCTION public.compute_pool_read_authority(text,text,text,text,text,text,text,text,text,text) TO ccp_pool_grant_reader;
