-- Candidate only: not a numbered migration, deployment or execution permit.
-- Apply after versioned_compute_resources.sql and compute_pool_read_grants.sql
-- in an isolated database. The platform administrator owns the mapping.
-- One immutable mapping per exact project revision/pool/provider/class;
-- changing policy requires a new project revision, not a second quota ledger.
-- The caller must independently authenticate the subject and classify the intent.
-- No inventory grant is an execution grant. Kueue remains quota authority.
DO $preflight$
BEGIN
    IF (SELECT count(*) FROM pg_catalog.pg_roles r
        WHERE r.rolname IN ('ccp_quota_binding_owner','ccp_quota_binding_reader')
          AND NOT (r.rolcanlogin OR r.rolinherit OR r.rolsuper OR r.rolcreatedb
                   OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls)
          AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m WHERE m.member=r.oid)
          AND NOT pg_catalog.has_database_privilege(r.oid,pg_catalog.current_database(),'CREATE')
          AND NOT pg_catalog.has_schema_privilege(r.oid,'public','CREATE')) <> 2
       OR EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m JOIN pg_catalog.pg_roles r ON r.oid=m.roleid
                  WHERE r.rolname IN ('ccp_quota_binding_owner','ccp_quota_binding_reader')) THEN
        RAISE EXCEPTION 'quota binding role preflight: restricted roles missing or unsafe';
    END IF;
END;
$preflight$;

-- v0.1 candidate restricts the permitted domain to a single pinned flavor.
-- Its actual identity and Kueue admission remain independently unverified.
CREATE TABLE public.compute_quota_bindings (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    project_revision bigint NOT NULL,
    pool_id text NOT NULL,
    pool_revision bigint NOT NULL,
    provider_id text NOT NULL,
    workload_class text NOT NULL CHECK (workload_class ~ '^[a-z0-9][a-z0-9._-]{0,127}$'),
    cluster_namespace_uid text NOT NULL CHECK (length(cluster_namespace_uid) BETWEEN 1 AND 256 AND cluster_namespace_uid !~ '[[:space:][:cntrl:]/]' AND strpos(namespace_uid,chr(92))=0 AND strpos(cluster_namespace_uid,chr(92))=0),
    namespace_name text NOT NULL CHECK (length(namespace_name) BETWEEN 1 AND 63 AND namespace_name ~ '^[a-z0-9]([a-z0-9-]*[a-z0-9])?$' AND namespace_name <> 'kube-system'),
    namespace_uid text NOT NULL CHECK (length(namespace_uid) BETWEEN 1 AND 256 AND namespace_uid !~ '[[:space:][:cntrl:]/]' AND strpos(namespace_uid,chr(92))=0),
    local_queue_name text NOT NULL CHECK (length(local_queue_name) BETWEEN 1 AND 63 AND local_queue_name ~ '^[a-z0-9]([a-z0-9-]*[a-z0-9])?$'),
    local_queue_uid text NOT NULL CHECK (length(local_queue_uid) BETWEEN 1 AND 256 AND local_queue_uid !~ '[[:space:][:cntrl:]/]' AND strpos(local_queue_uid,chr(92))=0),
    cluster_queue_name text NOT NULL CHECK (length(cluster_queue_name) BETWEEN 1 AND 63 AND cluster_queue_name ~ '^[a-z0-9]([a-z0-9-]*[a-z0-9])?$'),
    cluster_queue_uid text NOT NULL CHECK (length(cluster_queue_uid) BETWEEN 1 AND 256 AND cluster_queue_uid !~ '[[:space:][:cntrl:]/]' AND strpos(cluster_queue_uid,chr(92))=0),
    flavor_name text NOT NULL CHECK (length(flavor_name) BETWEEN 1 AND 63 AND flavor_name ~ '^[a-z0-9]([a-z0-9-]*[a-z0-9])?$'),
    flavor_uid text NOT NULL CHECK (length(flavor_uid) BETWEEN 1 AND 256 AND flavor_uid !~ '[[:space:][:cntrl:]/]' AND strpos(flavor_uid,chr(92))=0),
    not_before timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    provisioned_by text NOT NULL DEFAULT session_user,
    provisioned_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id,project_id,project_revision,pool_id,provider_id,workload_class),
    FOREIGN KEY (tenant_id,project_id,project_revision,pool_id)
        REFERENCES public.compute_project_pool_revision_refs(tenant_id,project_id,project_revision,pool_id),
    FOREIGN KEY (tenant_id,pool_id,pool_revision,provider_id)
        REFERENCES public.compute_pool_provider_revision_routes(tenant_id,pool_id,pool_revision,provider_id),
    CHECK (cluster_namespace_uid <> namespace_uid),
    CHECK (isfinite(not_before) AND isfinite(expires_at) AND not_before < expires_at),
    CHECK (revoked_at IS NULL OR isfinite(revoked_at))
);
CREATE FUNCTION public.compute_quota_binding_guard()
RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,pg_temp
AS $guard$
BEGIN
    IF TG_OP='INSERT' THEN
        IF NEW.revoked_at IS NULL AND EXISTS (
            SELECT 1 FROM public.compute_project_pool_revision_refs e
            WHERE e.tenant_id=NEW.tenant_id AND e.project_id=NEW.project_id
              AND e.project_revision=NEW.project_revision AND e.pool_id=NEW.pool_id
              AND e.pool_revision=NEW.pool_revision
        ) THEN
            NEW.provisioned_by := session_user;
            NEW.provisioned_at := pg_catalog.clock_timestamp();
            RETURN NEW;
        END IF;
    ELSIF TG_OP='UPDATE' THEN
        IF OLD.revoked_at IS NULL AND NEW.revoked_at IS NOT NULL
           AND NEW.revoked_at <= pg_catalog.clock_timestamp()
           AND (to_jsonb(NEW)-'revoked_at')=(to_jsonb(OLD)-'revoked_at') THEN
            RETURN NEW;
        END IF;
    END IF;
    RAISE EXCEPTION 'quota binding mutation or mismatched revision rejected' USING ERRCODE='55000';
END;
$guard$;
CREATE TRIGGER compute_quota_binding_guard BEFORE INSERT OR UPDATE OR DELETE ON public.compute_quota_bindings
FOR EACH ROW EXECUTE FUNCTION public.compute_quota_binding_guard();
CREATE TRIGGER compute_quota_binding_no_truncate BEFORE TRUNCATE ON public.compute_quota_bindings
FOR EACH STATEMENT EXECUTE FUNCTION public.compute_versioned_resource_ref_immutable();
REVOKE ALL ON public.compute_quota_bindings FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO ccp_quota_binding_owner,ccp_quota_binding_reader;
GRANT SELECT ON public.compute_quota_bindings,public.compute_pool_provider_revision_routes,
    public.compute_projects,public.compute_pools,public.compute_project_pool_revision_refs,
    public.compute_project_revisions,public.compute_pool_revisions,public.compute_providers,
    public.compute_service_identities,public.compute_service_project_grants TO ccp_quota_binding_owner;

-- No caller-supplied queue/UID/time/revision: return pins from the current
-- sealed policy graph only. REGISTERED excludes drain; it is NOT READY.
CREATE FUNCTION public.compute_quota_binding_route(
    p_subject text,p_tenant text,p_project text,p_pool text,p_provider text,p_class text
) RETURNS TABLE (
    policy_revision bigint,project_version bigint,pool_revision bigint,pool_version bigint,
    provider_version bigint,topology_revision bigint,cluster_scope text,cluster_uid text,
    cluster_namespace_uid text,namespace_name text,namespace_uid text,
    local_queue_name text,local_queue_uid text,cluster_queue_name text,cluster_queue_uid text,
    flavor_name text,flavor_uid text,observed_at timestamptz,expires_at timestamptz,service_name text
) LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog,pg_temp
AS $route$
    SELECT b.project_revision,j.version,b.pool_revision,p.version,v.version,r.topology_revision,
           r.cluster_scope,r.cluster_uid,b.cluster_namespace_uid,b.namespace_name,b.namespace_uid,
           b.local_queue_name,b.local_queue_uid,b.cluster_queue_name,b.cluster_queue_uid,
           b.flavor_name,b.flavor_uid,c.at,LEAST(b.expires_at,i.expires_at,s.expires_at),i.service_name
    FROM public.compute_quota_bindings b
    JOIN public.compute_projects j ON j.tenant_id=b.tenant_id AND j.project_id=b.project_id
         AND j.current_revision=b.project_revision AND j.state='ACTIVE'
    JOIN public.compute_pools p ON p.tenant_id=b.tenant_id AND p.pool_id=b.pool_id
         AND p.current_revision=b.pool_revision AND p.state='ACTIVE'
    JOIN public.compute_project_revisions jr ON jr.tenant_id=j.tenant_id AND jr.project_id=j.project_id
         AND jr.revision=j.current_revision AND jr.sealed
    JOIN public.compute_pool_revisions pr ON pr.tenant_id=p.tenant_id AND pr.pool_id=p.pool_id
         AND pr.revision=p.current_revision AND pr.sealed
    JOIN public.compute_project_pool_revision_refs e ON e.tenant_id=b.tenant_id AND e.project_id=b.project_id
         AND e.project_revision=b.project_revision AND e.pool_id=b.pool_id AND e.pool_revision=b.pool_revision
    JOIN public.compute_pool_provider_revision_routes r ON r.tenant_id=b.tenant_id AND r.pool_id=b.pool_id
         AND r.pool_revision=b.pool_revision AND r.provider_id=b.provider_id
    JOIN public.compute_providers v ON v.provider_id=r.provider_id AND v.cluster_scope=r.cluster_scope AND v.state='REGISTERED'
    JOIN public.compute_service_identities i ON i.spiffe_id=p_subject AND i.tenant_id=b.tenant_id
    JOIN public.compute_service_project_grants s ON s.spiffe_id=i.spiffe_id AND s.tenant_id=b.tenant_id AND s.project_id=b.project_id
    CROSS JOIN (SELECT pg_catalog.statement_timestamp() AS at) c
    WHERE b.tenant_id=p_tenant AND b.project_id=p_project AND b.pool_id=p_pool
      AND b.provider_id=p_provider AND b.workload_class=p_class
      AND b.revoked_at IS NULL AND b.not_before<=c.at AND b.expires_at>c.at
      AND i.status='ACTIVE' AND i.not_before<=c.at AND (i.expires_at IS NULL OR i.expires_at>c.at)
      AND s.status='ACTIVE' AND s.not_before<=c.at AND (s.expires_at IS NULL OR s.expires_at>c.at)
$route$;
REVOKE ALL ON FUNCTION public.compute_quota_binding_route(text,text,text,text,text,text) FROM PUBLIC;
GRANT CREATE ON SCHEMA public TO ccp_quota_binding_owner;
ALTER FUNCTION public.compute_quota_binding_route(text,text,text,text,text,text) OWNER TO ccp_quota_binding_owner;
REVOKE CREATE ON SCHEMA public FROM ccp_quota_binding_owner;
GRANT EXECUTE ON FUNCTION public.compute_quota_binding_route(text,text,text,text,text,text) TO ccp_quota_binding_reader;
