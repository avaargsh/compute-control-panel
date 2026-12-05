package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrHostDatabaseIdentity = errors.New("host database identity or effective privileges rejected")

// These opt-in constructors check an actual connection before returning an
// adapter. They do not grant privileges or change the login. The caller must
// own the pool and ensure every subsequent connection uses the same restricted
// identity. This startup check is not a per-transaction or ongoing ACL fence.
func NewCheckedHostCRLReader(ctx context.Context, db *sql.DB) (*HostCRLReader, error) {
	if err := verifyHostDatabaseIdentity(ctx, db, "ccp_host_crl_reader"); err != nil {
		return nil, err
	}
	return NewHostCRLReader(db)
}

func NewCheckedHostCRLAuthority(ctx context.Context, db *sql.DB) (*HostCRLAuthority, error) {
	if err := verifyHostDatabaseIdentity(ctx, db, "ccp_host_crl_publisher"); err != nil {
		return nil, err
	}
	return NewHostCRLAuthority(db)
}

func NewCheckedHostSessionRepository(ctx context.Context, db *sql.DB) (*Repository, error) {
	if err := verifyHostDatabaseIdentity(ctx, db, "ccp_host_session_writer"); err != nil {
		return nil, err
	}
	return NewRepository(db)
}

func verifyHostDatabaseIdentity(ctx context.Context, db *sql.DB, role string) error {
	if ctx == nil || ctx.Err() != nil || db == nil {
		return ErrHostDatabaseIdentity
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return ErrHostDatabaseIdentity
	}
	defer conn.Close()
	var restricted bool
	err = conn.QueryRowContext(ctx, `
		SELECT session_user = $1 AND current_user = $1 AND r.rolcanlogin
		  AND NOT (r.rolsuper OR r.rolcreaterole OR r.rolcreatedb
		    OR r.rolreplication OR r.rolbypassrls OR r.rolinherit)
		  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m WHERE m.member = r.oid)
		  AND NOT pg_catalog.has_database_privilege(current_user, current_database(), 'CREATE')
		  AND NOT pg_catalog.has_schema_privilege(current_user, 'public', 'CREATE')
		  AND pg_catalog.current_setting('session_replication_role') = 'origin'
		  AND NOT pg_catalog.has_parameter_privilege(current_user, 'session_replication_role', 'SET')
		  AND NOT pg_catalog.has_parameter_privilege(current_user, 'session_replication_role', 'ALTER SYSTEM')
		FROM pg_catalog.pg_roles r WHERE r.rolname = current_user`, role).Scan(&restricted)
	if err != nil || !restricted {
		return ErrHostDatabaseIdentity
	}
	switch role {
	case "ccp_host_crl_reader", "ccp_host_crl_publisher":
		var read, publish, raw, create bool
		err = conn.QueryRowContext(ctx, `
			SELECT
			  pg_catalog.has_function_privilege(current_user, 'ccp_host_crl.load_checkpoint()', 'EXECUTE'),
			  pg_catalog.has_function_privilege(current_user, 'ccp_host_crl.compare_and_swap(bigint,bytea,bigint,bytea,bytea)', 'EXECUTE'),
			  pg_catalog.has_table_privilege(current_user, 'ccp_host_crl.checkpoint', 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
			  OR pg_catalog.has_any_column_privilege(current_user, 'ccp_host_crl.checkpoint', 'SELECT,INSERT,UPDATE,REFERENCES'),
			  pg_catalog.has_schema_privilege(current_user, 'ccp_host_crl', 'CREATE')`).Scan(&read, &publish, &raw, &create)
		if err != nil || !read || publish != (role == "ccp_host_crl_publisher") || raw || create {
			return ErrHostDatabaseIdentity
		}
	case "ccp_host_session_writer":
		var resolve, start, heartbeat, rawStart, rawHeartbeat, rawTables bool
		err = conn.QueryRowContext(ctx, `
			SELECT
			  pg_catalog.has_function_privilege(current_user, 'public.compute_host_identity_subject_resolve(text)', 'EXECUTE'),
			  pg_catalog.has_function_privilege(current_user, 'public.compute_host_session_start_authenticated(text,bigint,text,integer)', 'EXECUTE'),
			  pg_catalog.has_function_privilege(current_user, 'public.compute_host_session_heartbeat_authenticated(text,bigint,text,bigint,text)', 'EXECUTE'),
			  pg_catalog.has_function_privilege(current_user, 'public.compute_host_session_start(text,text,text,text,text,bigint,text,integer)', 'EXECUTE'),
			  pg_catalog.has_function_privilege(current_user, 'public.compute_host_session_heartbeat(text,text,text,text,text,bigint,text,bigint,text)', 'EXECUTE'),
			  EXISTS (
			    SELECT 1 FROM (VALUES
			      ('public.compute_host_sessions'::regclass),
			      ('public.compute_host_session_heartbeats'::regclass),
			      ('public.compute_host_identity_subject_grants'::regclass),
			      ('public.compute_host_identity_subject_grant_audit'::regclass)
			    ) AS protected(relation)
			    WHERE pg_catalog.has_table_privilege(current_user, relation, 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
			       OR pg_catalog.has_any_column_privilege(current_user, relation, 'SELECT,INSERT,UPDATE,REFERENCES')
			  )`).Scan(&resolve, &start, &heartbeat, &rawStart, &rawHeartbeat, &rawTables)
		if err != nil || !resolve || !start || !heartbeat || rawStart || rawHeartbeat || rawTables {
			return ErrHostDatabaseIdentity
		}
	default:
		return ErrHostDatabaseIdentity
	}
	if ctx.Err() != nil {
		return ErrHostDatabaseIdentity
	}
	return nil
}
