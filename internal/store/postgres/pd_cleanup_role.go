package postgres

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

var ErrPDCleanupWorkerRole = errors.New("PD cleanup journal requires a restricted, exactly mapped PostgreSQL login")

// OpenRestrictedPDCleanupRepository is the production bootstrap for a
// cleanup consumer, not the cleanup acceptance authority. It refuses an
// admin, unmapped login, role switching, a mismatched trusted scope and
// unrelated journal privileges. PostgreSQL RLS independently enforces
// scope on each statement. The caller owns the returned pool.
func OpenRestrictedPDCleanupRepository(ctx context.Context, dsn string, owner PDIntentOwner,
	providerID, poolID, targetID string) (*Repository, *sql.DB, error) {
	if ctx == nil || strings.TrimSpace(dsn) == "" || !validPDIntentOwner(owner) ||
		!outboxLabel(providerID) || !outboxLabel(poolID) || !outboxLabel(targetID) {
		return nil, nil, ErrPDCleanupWorkerRole
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, nil, ErrPDCleanupWorkerRole
	}
	for _, key := range []string{"role", "session_authorization", "search_path", "options", "session_replication_role", "row_security"} {
		if _, ok := cfg.RuntimeParams[key]; ok {
			return nil, nil, ErrPDCleanupWorkerRole
		}
	}
	if cfg.ConnectTimeout <= 0 {
		cfg.ConnectTimeout = 5 * time.Second
	}
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	cfg.RuntimeParams["search_path"] = "pg_catalog, public, pg_temp"
	// RLS scope checks are small indexed lookups; LLVM compilation of the
	// nested policy expressions can consume the entire short operation lease.
	cfg.RuntimeParams["jit"] = "off"
	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	if err := attestPDCleanupWorkerRole(ctx, db, owner, providerID, poolID, targetID); err != nil {
		_ = db.Close()
		return nil, nil, err
	}
	repo, err := NewRepository(db)
	if err != nil {
		_ = db.Close()
		return nil, nil, ErrPDCleanupWorkerRole
	}
	return repo, db, nil
}

func attestPDCleanupWorkerRole(ctx context.Context, db *sql.DB, owner PDIntentOwner, providerID, poolID, targetID string) error {
	var restricted bool
	err := db.QueryRowContext(ctx, `SELECT current_user=session_user AND r.rolcanlogin
		AND NOT (r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls OR r.rolinherit)
		AND pg_catalog.current_setting('search_path')='pg_catalog, public, pg_temp'
		AND pg_catalog.current_setting('session_replication_role')='origin'
		AND pg_catalog.current_setting('row_security')='on'
		AND NOT pg_catalog.has_parameter_privilege(current_user,'session_replication_role','SET')
		AND NOT pg_catalog.has_parameter_privilege(current_user,'session_replication_role','ALTER SYSTEM')
		AND NOT pg_catalog.has_database_privilege(current_user,pg_catalog.current_database(),'CREATE')
		AND NOT pg_catalog.has_schema_privilege(current_user,'public','CREATE')
		AND (SELECT count(*) FROM pg_catalog.pg_auth_members m WHERE m.member=r.oid)=1
		AND EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m JOIN pg_catalog.pg_roles g ON g.oid=m.roleid
			WHERE m.member=r.oid AND g.rolname='ccp_pd_cleanup_worker' AND m.inherit_option
			AND NOT m.set_option AND NOT m.admin_option AND NOT g.rolcanlogin
			AND NOT (g.rolsuper OR g.rolcreatedb OR g.rolcreaterole OR g.rolreplication OR g.rolbypassrls OR g.rolinherit)
			AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members parent WHERE parent.member=g.oid))
		AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles other WHERE other.oid<>r.oid
			AND pg_catalog.pg_has_role(current_user,other.oid,'SET'))
		AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_database d WHERE d.datdba=r.oid)
		AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_namespace n WHERE n.nspowner=r.oid)
		AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c WHERE c.relowner=r.oid)
		AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_proc p WHERE p.proowner=r.oid)
		AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) a WHERE a.grantee=r.oid)
		AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_attribute c CROSS JOIN LATERAL pg_catalog.aclexplode(c.attacl) a WHERE a.grantee=r.oid)
		AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
			WHERE n.nspname='public' AND c.relkind IN ('r','p','v','m','f')
			AND (pg_catalog.has_table_privilege(current_user,c.oid,'DELETE,TRUNCATE,TRIGGER,REFERENCES')
				OR pg_catalog.has_any_column_privilege(current_user,c.oid,'REFERENCES')
				OR (c.relname NOT IN ('compute_workloads','compute_allocations','compute_operations','compute_outbox_events',
					'compute_resource_observations','compute_pd_intents','compute_pd_promotions','compute_pd_intent_fences','kueue_job_create_pins')
					AND pg_catalog.has_any_column_privilege(current_user,c.oid,'SELECT,INSERT,UPDATE'))))
		AND (SELECT count(*)=9 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
			WHERE n.nspname='public' AND c.relrowsecurity AND c.relname IN
			('compute_workloads','compute_allocations','compute_operations','compute_outbox_events','compute_resource_observations',
			 'compute_pd_intents','compute_pd_promotions','compute_pd_intent_fences','kueue_job_create_pins'))
		AND EXISTS (SELECT 1 FROM public.compute_pd_cleanup_worker_binding() b
			WHERE b.tenant_id=$1 AND b.project_id=$2 AND b.owner_service=$3 AND b.owner_resource_type=$4
			AND b.owner_resource_id=$5 AND b.provider_id=$6 AND b.pool_id=$7 AND b.target_resource_id=$8)
		FROM pg_catalog.pg_roles r WHERE r.rolname=current_user`, owner.TenantID, owner.ProjectID, owner.Service,
		owner.ResourceType, owner.ResourceID, providerID, poolID, targetID).Scan(&restricted)
	if err != nil || !restricted {
		// Do not disclose DSN, catalog details or credentials in worker errors.
		return ErrPDCleanupWorkerRole
	}
	return nil
}
