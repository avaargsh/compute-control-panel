package postgres

import (
	"context"
	"database/sql"
)

// CheckPoolReaderDeployment is a read-only startup candidate check for a
// dedicated PostgreSQL 16+ pool reader login. The expected login must come
// from trusted deployment configuration, not a request or evidence file.
// This is a point-in-time check on one connection, not per-request/session
// attestation, a schema fingerprint, or a substitute for independent DBA
// review. The caller must still authenticate each workload and verify evidence.
func CheckPoolReaderDeployment(ctx context.Context, db *sql.DB, expectedLogin string, requireHostRoutes bool) error {
	if ctx == nil || db == nil || expectedLogin == "" {
		return ErrPoolGrantDenied
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return ErrPoolGrantDenied
	}
	defer conn.Close()
	var trusted bool
	err = conn.QueryRowContext(ctx, `
		SELECT session_user = current_user AND current_user = $1
		  AND r.rolcanlogin AND NOT (r.rolsuper OR r.rolinherit OR r.rolcreatedb
		    OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls)
		  AND pg_catalog.current_setting('session_replication_role') = 'origin'
		  AND NOT pg_catalog.has_parameter_privilege(current_user, 'session_replication_role', 'SET')
		  AND NOT pg_catalog.has_parameter_privilege(current_user, 'session_replication_role', 'ALTER SYSTEM')
		  AND NOT pg_catalog.has_database_privilege(current_user, pg_catalog.current_database(), 'CREATE')
		  AND NOT pg_catalog.has_schema_privilege(current_user, 'public', 'CREATE')
		  AND pg_catalog.has_schema_privilege(current_user, 'public', 'USAGE')
		  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles o
		    WHERE o.oid <> r.oid AND pg_catalog.pg_has_role(current_user, o.oid, 'SET'))
		  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m WHERE m.roleid = r.oid)
		  AND (SELECT count(*) FROM pg_catalog.pg_auth_members m WHERE m.member = r.oid) = 1
		  AND EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m
		    JOIN pg_catalog.pg_roles reader ON reader.oid = m.roleid
		    WHERE m.member = r.oid AND reader.rolname = 'ccp_pool_grant_reader'
		      AND m.inherit_option AND NOT m.set_option AND NOT m.admin_option)
		  AND (SELECT count(*) FROM pg_catalog.pg_roles g
		    WHERE g.rolname IN ('ccp_pool_grant_owner', 'ccp_pool_grant_reader')
		      AND NOT (g.rolcanlogin OR g.rolsuper OR g.rolinherit OR g.rolcreatedb
		        OR g.rolcreaterole OR g.rolreplication OR g.rolbypassrls)
		      AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m WHERE m.member = g.oid)
		      AND NOT pg_catalog.has_schema_privilege(g.oid, 'public', 'CREATE')
		      AND NOT pg_catalog.has_database_privilege(g.oid, pg_catalog.current_database(), 'CREATE')) = 2
		  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m
		    JOIN pg_catalog.pg_roles g ON g.oid = m.roleid
		    WHERE g.rolname = 'ccp_pool_grant_owner')
		FROM pg_catalog.pg_roles r WHERE r.rolname = current_user
	`, expectedLogin).Scan(&trusted)
	if err != nil || !trusted {
		return ErrPoolGrantDenied
	}
	tables := []string{
		"public.compute_pool_read_grants",
		"public.compute_pool_provider_revision_routes",
		"public.compute_pool_source_keys",
		"public.compute_pool_source_revocations",
		"public.compute_service_identities",
		"public.compute_service_project_grants",
		"public.compute_projects",
		"public.compute_pools",
		"public.compute_project_pool_revision_refs",
		"public.compute_project_revisions",
		"public.compute_pool_revisions",
		"public.compute_providers",
	}
	functions := []string{
		"public.compute_pool_read_authority(text,text,text,text,text,text,text,text,text,text)",
		"public.compute_pool_source_authority(text,text,text,text,text,text,text,text,text,text,text)",
	}
	if requireHostRoutes {
		tables = append(tables, "public.compute_pool_grant_host_routes", "public.compute_pool_grant_host_revocations", "public.compute_host_identity_bindings")
		functions = append(functions, "public.compute_pool_host_routes(text,text,text,text,text,text,text,text,text,text,text)")
	}
	for _, table := range tables {
		err := conn.QueryRowContext(ctx, `
			SELECT NOT (
				pg_catalog.has_table_privilege(current_user, $1, 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
				OR pg_catalog.has_any_column_privilege(current_user, $1, 'SELECT,INSERT,UPDATE,REFERENCES')
			)
		`, table).Scan(&trusted)
		if err != nil || !trusted {
			return ErrPoolGrantDenied
		}
	}
	for _, function := range functions {
		err := conn.QueryRowContext(ctx, `
			SELECT p.prosecdef AND g.rolname = 'ccp_pool_grant_owner'
			  AND l.lanname = 'sql'
			  AND p.proconfig = ARRAY['search_path=pg_catalog, pg_temp']::text[]
			  AND pg_catalog.has_function_privilege(current_user, p.oid, 'EXECUTE')
			  AND NOT EXISTS (
			    SELECT 1 FROM pg_catalog.aclexplode(COALESCE(p.proacl, pg_catalog.acldefault('f', p.proowner))) a
			    WHERE a.grantee = 0 AND a.privilege_type = 'EXECUTE'
			  )
			FROM pg_catalog.pg_proc p
			JOIN pg_catalog.pg_roles g ON g.oid = p.proowner
			JOIN pg_catalog.pg_language l ON l.oid = p.prolang
			WHERE p.oid = pg_catalog.to_regprocedure($1)
		`, function).Scan(&trusted)
		if err != nil || !trusted {
			return ErrPoolGrantDenied
		}
	}
	if ctx.Err() != nil {
		return ErrPoolGrantDenied
	}
	return nil
}
