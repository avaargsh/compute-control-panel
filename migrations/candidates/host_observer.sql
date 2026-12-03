-- Candidate ONLY: not installed by the numbered migration runner.
-- Requires the existing 0023/0024 HostSession schema. Review and promote
-- after #244's migrations are integrated. No deployment login is provisioned.
-- Roles are cluster-wide. A second database may reuse only a clean
-- NOLOGIN role; do not silently repair an unsafe pre-existing role.
DO $observer_preflight$
DECLARE
    observer_oid oid;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname='ccp_host_observer') THEN
        CREATE ROLE ccp_host_observer NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    SELECT oid INTO observer_oid FROM pg_catalog.pg_roles
    WHERE rolname='ccp_host_observer' AND NOT rolcanlogin AND NOT rolsuper
      AND NOT rolinherit AND NOT rolcreatedb AND NOT rolcreaterole
      AND NOT rolreplication AND NOT rolbypassrls;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'unsafe HostObserver role attributes';
    END IF;
    -- CASE guards object-specific privilege functions against planner
    -- reordering of WHERE predicates on the mixed pg_class catalog.
    IF EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members WHERE member=observer_oid OR roleid=observer_oid)
       OR EXISTS (SELECT 1 FROM pg_catalog.pg_database WHERE datdba=observer_oid)
       OR EXISTS (SELECT 1 FROM pg_catalog.pg_namespace WHERE nspowner=observer_oid)
       OR EXISTS (SELECT 1 FROM pg_catalog.pg_class WHERE relowner=observer_oid)
       OR EXISTS (SELECT 1 FROM pg_catalog.pg_proc WHERE proowner=observer_oid)
       OR EXISTS (SELECT 1 FROM pg_catalog.pg_default_acl WHERE defaclrole=observer_oid)
       OR pg_catalog.has_database_privilege(observer_oid,pg_catalog.current_database(),'CREATE')
       OR pg_catalog.has_schema_privilege(observer_oid,'public','CREATE')
       OR pg_catalog.has_parameter_privilege(observer_oid,'session_replication_role','SET')
       OR pg_catalog.has_parameter_privilege(observer_oid,'session_replication_role','ALTER SYSTEM')
       OR EXISTS (
           SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
           WHERE n.nspname='public'
             AND CASE WHEN c.relkind IN ('r','p','v','m','f') THEN
               (pg_catalog.has_table_privilege(observer_oid,c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
                OR pg_catalog.has_any_column_privilege(observer_oid,c.oid,'SELECT,INSERT,UPDATE,REFERENCES'))
               ELSE false END
       )
       OR EXISTS (
           SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
           WHERE n.nspname='public'
             AND CASE WHEN c.relkind='S' THEN
               pg_catalog.has_sequence_privilege(observer_oid,c.oid,'USAGE,SELECT,UPDATE')
               ELSE false END
       ) THEN
        RAISE EXCEPTION 'unsafe HostObserver existing authority';
    END IF;
END;
$observer_preflight$;
GRANT USAGE ON SCHEMA public TO ccp_host_observer;
GRANT SELECT (registered_at) ON public.compute_host_identity_subject_grants TO ccp_host_session_guard_owner;

CREATE FUNCTION public.compute_host_observer_snapshot(
    p_tenant text, p_subject text, p_host text, p_provider text,
    p_cluster text, p_node_uid text
) RETURNS TABLE (
    epoch bigint, sequence bigint, observed_at timestamptz,
    issued_at timestamptz, session_expires_at timestamptz,
    recorded_at timestamptz
)
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $snapshot$
    WITH db_clock AS MATERIALIZED (
        SELECT pg_catalog.statement_timestamp() AS observed_at
    )
    SELECT COALESCE(s.epoch, 0), COALESCE(h.sequence, 0), c.observed_at,
           s.issued_at, s.expires_at, h.recorded_at
    FROM public.compute_host_identity_subject_grants AS g
    JOIN public.compute_host_identity_bindings AS b
      ON b.host_id=g.host_id AND b.provider_id=g.provider_id
     AND b.cluster_scope=g.cluster_scope AND b.node_uid=g.node_uid
     AND b.subject=g.subject
    JOIN public.compute_providers AS p
      ON p.provider_id=b.provider_id AND p.cluster_scope=b.cluster_scope
    CROSS JOIN db_clock AS c
    LEFT JOIN LATERAL (
        SELECT s0.* FROM public.compute_host_sessions AS s0
        WHERE s0.host_id=b.host_id ORDER BY s0.epoch DESC LIMIT 1
    ) AS s ON true
    LEFT JOIN LATERAL (
        SELECT h0.sequence, h0.digest, h0.recorded_at
        FROM public.compute_host_session_heartbeats AS h0
        WHERE h0.host_id=s.host_id AND h0.epoch=s.epoch
        ORDER BY h0.sequence DESC LIMIT 1
    ) AS h ON true
    WHERE g.tenant_id=p_tenant AND g.subject=p_subject AND g.host_id=p_host
      AND g.provider_id=p_provider AND g.cluster_scope=p_cluster AND g.node_uid=p_node_uid
      AND g.service_name='compute-host-agent' AND g.revoked_at IS NULL
      AND p.state='REGISTERED' AND pg_catalog.isfinite(g.not_before)
      AND pg_catalog.isfinite(g.registered_at)
      AND g.not_before<=c.observed_at AND g.registered_at<=c.observed_at
      AND (g.expires_at IS NULL OR
           (pg_catalog.isfinite(g.expires_at) AND g.expires_at>c.observed_at))
      AND (s.epoch IS NULL OR (
           s.host_id=b.host_id AND s.provider_id=b.provider_id
           AND s.cluster_scope=b.cluster_scope AND s.node_uid=b.node_uid
           AND s.subject=b.subject AND s.epoch>0 AND s.session_id<>''
           AND pg_catalog.isfinite(s.issued_at) AND pg_catalog.isfinite(s.expires_at)
           AND s.issued_at>=g.not_before AND s.issued_at>=g.registered_at
           AND s.issued_at<=c.observed_at AND s.expires_at>s.issued_at
           AND (g.expires_at IS NULL OR s.expires_at<=g.expires_at)
           AND (h.sequence IS NULL OR (
                h.sequence>0 AND h.digest ~ '^sha256:[0-9a-f]{64}$'
                AND pg_catalog.isfinite(h.recorded_at)
                AND h.recorded_at>=s.issued_at AND h.recorded_at<s.expires_at
                AND h.recorded_at<=c.observed_at
           ))
      ))
$snapshot$;
REVOKE ALL ON FUNCTION public.compute_host_observer_snapshot(text,text,text,text,text,text) FROM PUBLIC;
GRANT CREATE ON SCHEMA public TO ccp_host_session_guard_owner;
ALTER FUNCTION public.compute_host_observer_snapshot(text,text,text,text,text,text)
    OWNER TO ccp_host_session_guard_owner;
REVOKE CREATE ON SCHEMA public FROM ccp_host_session_guard_owner;
GRANT EXECUTE ON FUNCTION public.compute_host_observer_snapshot(text,text,text,text,text,text)
    TO ccp_host_observer;

-- This role is a trusted service-side observer, not a tenant-facing login.
-- Its caller must independently authorize the requested scope. The function
-- returns sanitized point-in-time facts, never session IDs, digests or grants.
DO $observer_acl$
DECLARE
    observer_oid oid := 'ccp_host_observer'::regrole;
    entry_oid oid := 'public.compute_host_observer_snapshot(text,text,text,text,text,text)'::regprocedure;
BEGIN
    IF EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members WHERE roleid=observer_oid OR member=observer_oid)
       OR pg_catalog.has_schema_privilege(observer_oid,'public','CREATE')
       OR pg_catalog.has_database_privilege(observer_oid,pg_catalog.current_database(),'CREATE')
       OR pg_catalog.has_function_privilege('ccp_host_session_writer',entry_oid,'EXECUTE')
       OR NOT pg_catalog.has_function_privilege(observer_oid,entry_oid,'EXECUTE')
       OR EXISTS (
           SELECT 1 FROM pg_catalog.pg_proc AS p
           CROSS JOIN LATERAL pg_catalog.aclexplode(p.proacl) AS a
           WHERE p.oid=entry_oid AND (a.grantee NOT IN (p.proowner,observer_oid) OR a.is_grantable)
       )
       OR EXISTS (
           SELECT 1 FROM pg_catalog.pg_class AS c
           JOIN pg_catalog.pg_namespace AS n ON n.oid=c.relnamespace
           WHERE n.nspname='public'
             AND CASE WHEN c.relkind IN ('r','p','v','m','f') THEN
               (pg_catalog.has_table_privilege(observer_oid,c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
                OR pg_catalog.has_any_column_privilege(observer_oid,c.oid,'SELECT,INSERT,UPDATE,REFERENCES'))
               ELSE false END
       ) THEN
        RAISE EXCEPTION 'unsafe HostObserver candidate role or ACL';
    END IF;
END;
$observer_acl$;
