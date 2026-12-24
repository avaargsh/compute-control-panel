package postgres

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"
)

func TestQuotaBindingReaderDeploymentRealPostgres(t *testing.T) {
	dsn := os.Getenv("CCP_QUOTA_PREFLIGHT_ADMIN_DSN")
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL 16+ database and roles")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ccp_quota_ci" || u.User == nil || u.User.Username() != "agent" {
		t.Fatal("expected isolated loopback admin in ccp_quota_ci")
	}
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	v := *u
	v.User = url.User("ccp_quota_ci_reader")
	db, err := sql.Open("pgx", v.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	const login = "ccp_quota_ci_reader"
	const database = "ccp_quota_ci"
	check := func(want bool) {
		t.Helper()
		err := CheckQuotaBindingReaderDeployment(ctx, db, login, database)
		if want && err != nil || !want && !errors.Is(err, ErrQuotaBindingUnavailable) {
			t.Fatalf("preflight want=%t: %v", want, err)
		}
	}
	exec := func(q string) {
		t.Helper()
		if _, err := admin.ExecContext(ctx, q); err != nil {
			t.Fatalf("fixture mutation %s: %v", q, err)
		}
	}
	check(true)
	for _, c := range []struct {
		name            string
		db              *sql.DB
		login, database string
	}{
		{"admin", admin, login, database},
		{"wrong-login", db, "another", database},
		{"wrong-database", db, login, "another"},
		{"nil-db", nil, login, database},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := CheckQuotaBindingReaderDeployment(ctx, c.db, c.login, c.database); !errors.Is(err, ErrQuotaBindingUnavailable) {
				t.Fatalf("wrong deployment accepted: %v", err)
			}
		})
	}
	f := quotaRouteFunction
	for _, c := range []struct{ name, drift, restore string }{
		{"login-inherit", "ALTER ROLE ccp_quota_ci_reader INHERIT", "ALTER ROLE ccp_quota_ci_reader NOINHERIT"},
		{"login-bypassrls", "ALTER ROLE ccp_quota_ci_reader BYPASSRLS", "ALTER ROLE ccp_quota_ci_reader NOBYPASSRLS"},
		{"set-role", "GRANT ccp_quota_binding_reader TO ccp_quota_ci_reader WITH SET TRUE", "GRANT ccp_quota_binding_reader TO ccp_quota_ci_reader WITH SET FALSE"},
		{"admin-option", "GRANT ccp_quota_binding_reader TO ccp_quota_ci_reader WITH ADMIN TRUE", "GRANT ccp_quota_binding_reader TO ccp_quota_ci_reader WITH ADMIN FALSE"},
		{"second-member", "GRANT ccp_quota_binding_reader TO ccp_kueue_job_binding WITH INHERIT TRUE, SET FALSE", "REVOKE ccp_quota_binding_reader FROM ccp_kueue_job_binding"},
		{"owner-member", "GRANT ccp_quota_binding_owner TO ccp_kueue_job_binding WITH INHERIT TRUE, SET FALSE", "REVOKE ccp_quota_binding_owner FROM ccp_kueue_job_binding"},
		{"schema-create", "GRANT CREATE ON SCHEMA public TO ccp_quota_ci_reader", "REVOKE CREATE ON SCHEMA public FROM ccp_quota_ci_reader"},
		{"database-create", "GRANT CREATE ON DATABASE ccp_quota_ci TO ccp_quota_ci_reader", "REVOKE CREATE ON DATABASE ccp_quota_ci FROM ccp_quota_ci_reader"},
		{"parameter-set", "GRANT SET ON PARAMETER session_replication_role TO ccp_quota_ci_reader", "REVOKE SET ON PARAMETER session_replication_role FROM ccp_quota_ci_reader"},
		{"table-read", "GRANT SELECT ON public.compute_quota_bindings TO ccp_quota_ci_reader", "REVOKE SELECT ON public.compute_quota_bindings FROM ccp_quota_ci_reader"},
		{"column-update", "GRANT UPDATE(revoked_at) ON public.compute_quota_bindings TO ccp_quota_ci_reader", "REVOKE UPDATE(revoked_at) ON public.compute_quota_bindings FROM ccp_quota_ci_reader"},
		{"sequence", "GRANT USAGE ON SEQUENCE public.compute_identity_directory_audit_event_id_seq TO ccp_quota_ci_reader", "REVOKE USAGE ON SEQUENCE public.compute_identity_directory_audit_event_id_seq FROM ccp_quota_ci_reader"},
		{"inventory-execute", "GRANT EXECUTE ON FUNCTION public.compute_pool_read_authority(text,text,text,text,text,text,text,text,text,text) TO ccp_quota_ci_reader", "REVOKE EXECUTE ON FUNCTION public.compute_pool_read_authority(text,text,text,text,text,text,text,text,text,text) FROM ccp_quota_ci_reader"},
		{"public-execute", "GRANT EXECUTE ON FUNCTION " + f + " TO PUBLIC", "REVOKE EXECUTE ON FUNCTION " + f + " FROM PUBLIC"},
		{"other-grantee", "GRANT EXECUTE ON FUNCTION " + f + " TO ccp_kueue_job_binding", "REVOKE EXECUTE ON FUNCTION " + f + " FROM ccp_kueue_job_binding"},
		{"reader-delegate", "GRANT EXECUTE ON FUNCTION " + f + " TO ccp_quota_binding_reader WITH GRANT OPTION", "REVOKE GRANT OPTION FOR EXECUTE ON FUNCTION " + f + " FROM ccp_quota_binding_reader"},
		{"missing-reader-execute", "REVOKE EXECUTE ON FUNCTION " + f + " FROM ccp_quota_binding_reader", "GRANT EXECUTE ON FUNCTION " + f + " TO ccp_quota_binding_reader"},
		{"invoker", "ALTER FUNCTION " + f + " SECURITY INVOKER", "ALTER FUNCTION " + f + " SECURITY DEFINER"},
		{"search-path", "ALTER FUNCTION " + f + " SET search_path=public", "ALTER FUNCTION " + f + " SET search_path=pg_catalog,pg_temp"},
		{"definer-owner", "ALTER FUNCTION " + f + " OWNER TO agent", "ALTER FUNCTION " + f + " OWNER TO ccp_quota_binding_owner"},
		{"owner-write", "GRANT UPDATE ON public.compute_quota_bindings TO ccp_quota_binding_owner", "REVOKE UPDATE ON public.compute_quota_bindings FROM ccp_quota_binding_owner"},
		{"owner-extra-read", "GRANT SELECT ON public.compute_identity_directory_audit TO ccp_quota_binding_owner", "REVOKE SELECT ON public.compute_identity_directory_audit FROM ccp_quota_binding_owner"},
		{"owner-missing-read", "REVOKE SELECT ON public.compute_quota_bindings FROM ccp_quota_binding_owner", "GRANT SELECT ON public.compute_quota_bindings TO ccp_quota_binding_owner"},
	} {
		t.Run(c.name, func(t *testing.T) {
			exec(c.drift)
			defer func() { exec(c.restore); check(true) }()
			check(false)
		})
	}
	t.Run("cancelled", func(t *testing.T) {
		c, stop := context.WithCancel(ctx)
		stop()
		if err := CheckQuotaBindingReaderDeployment(c, db, login, database); !errors.Is(err, ErrQuotaBindingUnavailable) {
			t.Fatal(err)
		}
	})
	t.Log("real PostgreSQL restricted login and committed ACL drift; no production grant or listener")
}
