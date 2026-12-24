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
	if !checkDedicatedExecuteRole(ctx, conn, expectedLogin, "ccp_pool_grant_reader", "ccp_pool_grant_owner") {
		return ErrPoolGrantDenied
	}
	var trusted bool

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
			SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_class c
			  WHERE c.oid = pg_catalog.to_regclass($1) AND c.relkind IN ('r','p'))
		`, table).Scan(&trusted)
		if err != nil || !trusted {
			return ErrPoolGrantDenied
		}
	}
	// Required relations must exist even when no ACL is present. The reader
	// must have no access to ANY public relation, not just those used by the
	// current authority functions (including optional host tables if present).
	if err := checkPoolPublicRelations(ctx, conn, false); err != nil {
		return err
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

// checkDedicatedExecuteRole checks the common role boundary for restricted
// SECURITY DEFINER readers. Role names come only from deployment code.
func checkDedicatedExecuteRole(ctx context.Context, conn *sql.Conn, expectedLogin, readerRole, ownerRole string) bool {
	var trusted bool
	err := conn.QueryRowContext(ctx, `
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
		    WHERE m.member = r.oid AND reader.rolname = $2
		      AND m.inherit_option AND NOT m.set_option AND NOT m.admin_option)
		  AND (SELECT count(*) FROM pg_catalog.pg_roles g
		    WHERE g.rolname IN ($3, $2)
		      AND NOT (g.rolcanlogin OR g.rolsuper OR g.rolinherit OR g.rolcreatedb
		        OR g.rolcreaterole OR g.rolreplication OR g.rolbypassrls)
		      AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m WHERE m.member = g.oid)
		      AND NOT pg_catalog.has_schema_privilege(g.oid, 'public', 'CREATE')
		      AND NOT pg_catalog.has_database_privilege(g.oid, pg_catalog.current_database(), 'CREATE')) = 2
		  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m
		    JOIN pg_catalog.pg_roles g ON g.oid = m.roleid
		    WHERE g.rolname = $3)
		FROM pg_catalog.pg_roles r WHERE r.rolname = current_user
	`, expectedLogin, readerRole, ownerRole).Scan(&trusted)
	return err == nil && trusted
}

// CheckPoolReadDeployment checks the two dedicated database login boundaries
// before constructing a Pool read handler. It never opens a listener or
// modifies PostgreSQL. The deployment must independently pin both DSNs to
// the intended database and recheck after credential, role or schema changes.
func CheckPoolReadDeployment(ctx context.Context, identityDB, grantDB *sql.DB, identityLogin, grantLogin string, requireHostRoutes bool) error {
	if identityDB == nil || grantDB == nil || identityDB == grantDB ||
		identityLogin == "" || grantLogin == "" || identityLogin == grantLogin {
		return ErrPoolGrantDenied
	}
	if err := CheckPoolIdentityDeployment(ctx, identityDB, identityLogin); err != nil {
		return err
	}
	return CheckPoolReaderDeployment(ctx, grantDB, grantLogin, requireHostRoutes)
}

// CheckPoolIdentityDeployment checks a directory-only login. It requires
// read access to both identity tables, no write or delegation privileges,
// no role memberships, and no other public relation or Pool-owner function
// access. This is a candidate point-in-time catalog check, not a complete
// database security audit or a substitute for per-request authentication.
func CheckPoolIdentityDeployment(ctx context.Context, db *sql.DB, expectedLogin string) error {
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
		  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m
		    WHERE m.member = r.oid OR m.roleid = r.oid)
		FROM pg_catalog.pg_roles r WHERE r.rolname = current_user
	`, expectedLogin).Scan(&trusted)
	if err != nil || !trusted {
		return ErrPoolGrantDenied
	}
	for _, table := range []string{"public.compute_service_identities", "public.compute_service_project_grants"} {
		err = conn.QueryRowContext(ctx, `
			SELECT pg_catalog.has_table_privilege(current_user, $1, 'SELECT')
			  AND NOT pg_catalog.has_table_privilege(current_user, $1,
			    'SELECT WITH GRANT OPTION,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
			  AND NOT pg_catalog.has_any_column_privilege(current_user, $1,
			    'SELECT WITH GRANT OPTION,INSERT,UPDATE,REFERENCES')
		`, table).Scan(&trusted)
		if err != nil || !trusted {
			return ErrPoolGrantDenied
		}
	}
	if err := checkPoolPublicRelations(ctx, conn, true); err != nil {
		return err
	}
	err = conn.QueryRowContext(ctx, `
		SELECT NOT EXISTS (
		  SELECT 1 FROM pg_catalog.pg_proc p
		  JOIN pg_catalog.pg_roles g ON g.oid = p.proowner
		  JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
		  WHERE n.nspname = 'public' AND g.rolname = 'ccp_pool_grant_owner'
		    AND pg_catalog.has_function_privilege(current_user, p.oid, 'EXECUTE')
		)
	`).Scan(&trusted)
	if err != nil || !trusted || ctx.Err() != nil {
		return ErrPoolGrantDenied
	}
	return nil
}

// Scan the existing public schema, including future relations and effective
// table, column and sequence privileges inherited through groups or PUBLIC.
// The directory login's two separately checked tables are its only exception.
func checkPoolPublicRelations(ctx context.Context, conn *sql.Conn, allowDirectory bool) error {
	var trusted bool
	err := conn.QueryRowContext(ctx, `
		SELECT NOT EXISTS (
		  SELECT 1 FROM pg_catalog.pg_class c
		  JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		  WHERE n.nspname = 'public'
		    AND (NOT $1::boolean OR c.relname NOT IN ('compute_service_identities', 'compute_service_project_grants'))
		    AND CASE
		      WHEN c.relkind IN ('r','p','v','m','f') THEN
		        pg_catalog.has_table_privilege(current_user, c.oid, 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
		        OR pg_catalog.has_any_column_privilege(current_user, c.oid, 'SELECT,INSERT,UPDATE,REFERENCES')
		      WHEN c.relkind = 'S' THEN
		        pg_catalog.has_sequence_privilege(current_user, c.oid, 'USAGE,SELECT,UPDATE')
		      ELSE FALSE
		    END
		)
	`, allowDirectory).Scan(&trusted)
	if err != nil || !trusted || ctx.Err() != nil {
		return ErrPoolGrantDenied
	}
	return nil
}
