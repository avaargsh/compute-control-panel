package postgres

import (
	"context"
	"database/sql"
)

const quotaRouteFunction = "public.compute_quota_binding_route(text,text,text,text,text,text)"

// CheckQuotaBindingReaderDeployment is a point-in-time, read-only candidate
// preflight for one independently configured PostgreSQL 16+ connection.
// This is neither a body/schema fingerprint nor effect-time authorization.
// An operator must independently pin the server/TLS/database and recheck
// after credential, role or schema changes. No runtime listener is mounted.
func CheckQuotaBindingReaderDeployment(ctx context.Context, db *sql.DB, expectedLogin, expectedDatabase string) error {
	deny := ErrQuotaBindingUnavailable
	if ctx == nil || ctx.Err() != nil || db == nil || expectedLogin == "" || expectedDatabase == "" {
		return deny
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return deny
	}
	defer conn.Close()
	if !checkDedicatedExecuteRole(ctx, conn, expectedLogin, "ccp_quota_binding_reader", "ccp_quota_binding_owner") {
		return deny
	}
	var ok bool
	// No second login may inherit the dedicated quota reader role, and
	// the expected database must be the actual one on this connection.
	err = conn.QueryRowContext(ctx, `
		SELECT pg_catalog.current_database() = $1
		  AND (SELECT count(*) FROM pg_catalog.pg_auth_members m
			   JOIN pg_catalog.pg_roles g ON g.oid=m.roleid
			   WHERE g.rolname='ccp_quota_binding_reader')=1
	`, expectedDatabase).Scan(&ok)
	if err != nil || !ok || checkPoolPublicRelations(ctx, conn, false) != nil {
		return deny
	}
	// Required tables exist and the definer owns no writable or unrelated
	// public relations. Include effective column and sequence privileges,
	// not merely direct table grants, and deny delegation.
	tables := []string{
		"compute_quota_bindings", "compute_pool_provider_revision_routes", "compute_projects", "compute_pools",
		"compute_project_pool_revision_refs", "compute_project_revisions", "compute_pool_revisions", "compute_providers",
		"compute_service_identities", "compute_service_project_grants",
	}
	err = conn.QueryRowContext(ctx, `
		SELECT (SELECT count(*) FROM pg_catalog.pg_class c
		        JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		        WHERE n.nspname='public' AND c.relname=ANY($1::text[]) AND c.relkind IN ('r','p')
		          AND pg_catalog.has_table_privilege('ccp_quota_binding_owner',c.oid,'SELECT'))=cardinality($1::text[])
		  AND NOT EXISTS (
		    SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		    WHERE n.nspname='public' AND CASE
			  WHEN c.relkind IN ('r','p','v','m','f') THEN
			    pg_catalog.has_table_privilege('ccp_quota_binding_owner',c.oid,'SELECT WITH GRANT OPTION,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
			    OR pg_catalog.has_any_column_privilege('ccp_quota_binding_owner',c.oid,'SELECT WITH GRANT OPTION,INSERT,UPDATE,REFERENCES')
			    OR (NOT (c.relname=ANY($1::text[])) AND
			        (pg_catalog.has_table_privilege('ccp_quota_binding_owner',c.oid,'SELECT')
			         OR pg_catalog.has_any_column_privilege('ccp_quota_binding_owner',c.oid,'SELECT')))
			  WHEN c.relkind='S' THEN
			    pg_catalog.has_sequence_privilege('ccp_quota_binding_owner',c.oid,'USAGE,SELECT,UPDATE')
			  ELSE FALSE END)
	`, tables).Scan(&ok)
	if err != nil || !ok {
		return deny
	}
	// Only the pinned SQL routine is executable by this reader. Trigger
	// functions cannot be invoked as ordinary routines. Review the exact
	// ACL, including PUBLIC, unexpected grantees and delegation.
	err = conn.QueryRowContext(ctx, `
		SELECT p.prosecdef AND owner.rolname='ccp_quota_binding_owner'
		  AND p.prokind='f' AND p.proretset AND lang.lanname='sql'
		  AND p.proconfig=ARRAY['search_path=pg_catalog, pg_temp']::text[]
		  AND pg_catalog.has_function_privilege(current_user,p.oid,'EXECUTE')
		  AND EXISTS (SELECT 1 FROM pg_catalog.aclexplode(p.proacl) a
		              JOIN pg_catalog.pg_roles g ON g.oid=a.grantee
		              WHERE g.rolname='ccp_quota_binding_reader' AND a.privilege_type='EXECUTE' AND NOT a.is_grantable)
		  AND NOT EXISTS (
		    SELECT 1 FROM pg_catalog.aclexplode(COALESCE(p.proacl,pg_catalog.acldefault('f',p.proowner))) a
		    LEFT JOIN pg_catalog.pg_roles g ON g.oid=a.grantee
		    WHERE a.grantee<>p.proowner AND
		          (g.rolname IS DISTINCT FROM 'ccp_quota_binding_reader' OR a.is_grantable OR a.privilege_type<>'EXECUTE'))
		  AND NOT EXISTS (
		    SELECT 1 FROM pg_catalog.pg_proc other JOIN pg_catalog.pg_namespace n ON n.oid=other.pronamespace
		    WHERE n.nspname='public' AND other.oid<>p.oid
		      AND other.prorettype NOT IN ('pg_catalog.trigger'::regtype,'pg_catalog.event_trigger'::regtype)
		      AND pg_catalog.has_function_privilege(current_user,other.oid,'EXECUTE'))
		FROM pg_catalog.pg_proc p
		JOIN pg_catalog.pg_roles owner ON owner.oid=p.proowner
		JOIN pg_catalog.pg_language lang ON lang.oid=p.prolang
		WHERE p.oid=pg_catalog.to_regprocedure($1)
	`, quotaRouteFunction).Scan(&ok)
	if err != nil || !ok || ctx.Err() != nil {
		return deny
	}
	return nil
}
