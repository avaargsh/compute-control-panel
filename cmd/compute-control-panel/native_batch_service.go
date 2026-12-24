package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/httpapi"
	"github.com/avaargsh/compute-control-panel/internal/identity"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/recovery"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

var (
	errNativeConfig    = errors.New("native batch: invalid configuration")
	errNativeDatabase  = errors.New("native batch: database authority unavailable")
	errNativeAdmission = errors.New("native batch: Kubernetes admission policy or route unavailable")
	errNativeTLS       = errors.New("native batch: TLS configuration or listener unavailable")
)

type nativeBatchConfig struct {
	ListenAddress    string                        `json:"listen_address"`
	Database         string                        `json:"database"`
	JournalLogin     string                        `json:"journal_login"`
	JournalDSNFile   string                        `json:"journal_dsn_file"`
	DirectoryLogin   string                        `json:"directory_login"`
	DirectoryDSNFile string                        `json:"directory_dsn_file"`
	BindingDSNFile   string                        `json:"binding_dsn_file"`
	TrustDomain      string                        `json:"trust_domain"`
	ServerCertFile   string                        `json:"server_cert_file"`
	ServerKeyFile    string                        `json:"server_key_file"`
	ClientCAFile     string                        `json:"client_ca_file"`
	APIURL           string                        `json:"api_url"`
	APICAFile        string                        `json:"api_ca_file"`
	RouteTokenFile   string                        `json:"route_token_file"`
	WriterTokenFile  string                        `json:"writer_token_file"`
	Grant            identity.NativeBatchGrant     `json:"grant"`
	Class            provider.JobPreviewPolicy     `json:"class"`
	Admission        provider.NativeBatchAdmission `json:"admission"`
}

// Read a bounded regular operator-controlled file, including projected Secret
// symlinks, without leaking paths or credentials in errors.
func nativeFile(path string, max int64) ([]byte, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errNativeConfig
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > max {
		return nil, errNativeConfig
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errNativeConfig
	}
	defer f.Close()
	now, err := f.Stat()
	if err != nil || !os.SameFile(info, now) || !now.Mode().IsRegular() {
		return nil, errNativeConfig
	}
	raw, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil || int64(len(raw)) > max || len(raw) == 0 {
		return nil, errNativeConfig
	}
	return raw, nil
}
func loadNativeConfig(path string) (nativeBatchConfig, error) {
	var c nativeBatchConfig
	raw, err := nativeFile(path, 64<<10)
	if err != nil {
		return c, err
	}
	if err := strictNativeConfigJSON(raw); err != nil {
		return c, err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return nativeBatchConfig{}, errNativeConfig
	}
	var rest any
	if err := d.Decode(&rest); err != io.EOF {
		return nativeBatchConfig{}, errNativeConfig
	}
	return c, nil
}

// Reject duplicate config keys, including alternate case spellings of Go
// fields, before typed decoding. The schema remains one explicit JSON object.
func strictNativeConfigJSON(raw []byte) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var walk func(int) error
	walk = func(depth int) error {
		if depth > 32 {
			return errNativeConfig
		}
		tok, err := d.Token()
		if err != nil {
			return errNativeConfig
		}
		switch tok {
		case json.Delim('{'):
			seen := map[string]bool{}
			for d.More() {
				k, err := d.Token()
				if err != nil {
					return errNativeConfig
				}
				name, ok := k.(string)
				if !ok {
					return errNativeConfig
				}
				name = strings.ToLower(name)
				if seen[name] {
					return errNativeConfig
				}
				seen[name] = true
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
			end, err := d.Token()
			if err != nil || end != json.Delim('}') {
				return errNativeConfig
			}
		case json.Delim('['):
			for d.More() {
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
			end, err := d.Token()
			if err != nil || end != json.Delim(']') {
				return errNativeConfig
			}
		default:
			if tok == nil {
				return errNativeConfig
			}
		}
		return nil
	}
	if err := walk(0); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errNativeConfig
	}
	return nil
}

func (c nativeBatchConfig) validate() error {
	host, port, err := net.SplitHostPort(c.ListenAddress)
	if err != nil || host != "127.0.0.1" || port == "" {
		return errNativeConfig
	} // development service: deliberate loopback-only listener.
	digest, err := provider.BoundedBatchCapabilityDigest(c.Class)
	if err != nil || c.Grant.Validate() != nil || digest != c.Grant.CapabilityDigest || c.Grant.TenantID != c.Class.TenantID || c.Grant.ProjectID != c.Class.ProjectID || c.Grant.ProviderID != c.Class.ProviderID || c.Grant.PoolID != c.Class.PoolID {
		return errNativeConfig
	}
	if _, err := provider.NativeBatchAdmissionManifest(c.Class, c.Admission); err != nil {
		return errNativeConfig
	}
	for _, v := range []string{c.Database, c.JournalLogin, c.DirectoryLogin, c.TrustDomain, c.APIURL} {
		if v == "" || v != strings.TrimSpace(v) {
			return errNativeConfig
		}
	}
	if c.JournalLogin == c.DirectoryLogin || c.JournalLogin == "ccp_kueue_job_binding" || c.DirectoryLogin == "ccp_kueue_job_binding" || c.WriterTokenFile == c.RouteTokenFile {
		return errNativeConfig
	}
	for _, p := range []string{c.JournalDSNFile, c.DirectoryDSNFile, c.BindingDSNFile, c.ServerCertFile, c.ServerKeyFile, c.ClientCAFile, c.APICAFile, c.RouteTokenFile, c.WriterTokenFile} {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return errNativeConfig
		}
	}
	return nil
}

// All credentials are external files. Rendering the required admission
// objects never opens a cluster connection or applies any change.
func renderNativeBatchAdmission(path string, w io.Writer) error {
	c, err := loadNativeConfig(path)
	if err != nil {
		return err
	}
	raw, err := provider.NativeBatchAdmissionManifest(c.Class, c.Admission)
	if err != nil {
		return errNativeConfig
	}
	_, err = fmt.Fprintln(w, string(raw))
	return err
}
func nativeBatchClassDigest(path string, w io.Writer) error {
	c, err := loadNativeConfig(path)
	if err != nil {
		return err
	}
	digest, err := provider.BoundedBatchCapabilityDigest(c.Class)
	if err != nil {
		return errNativeConfig
	}
	_, err = fmt.Fprintln(w, digest)
	return err
}

func openNativeDB(ctx context.Context, dsn, login, database string) (*sql.DB, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, errNativeDatabase
	}
	// Fix unqualified legacy read queries to the trusted catalog/public
	// schemas. Never inherit a DSN-provided search_path or role.
	if cfg.RuntimeParams["search_path"] != "" || cfg.RuntimeParams["role"] != "" || cfg.RuntimeParams["options"] != "" {
		return nil, errNativeDatabase
	}
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	cfg.RuntimeParams["search_path"] = "pg_catalog, public, pg_temp"
	cfg.ConnectTimeout = 5 * time.Second
	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	var trusted bool
	err = db.QueryRowContext(ctx, `SELECT session_user=$1 AND current_user=$1 AND current_database()=$2
		AND current_setting('server_version_num')::integer>=160000
		AND NOT rolsuper AND NOT rolcreaterole AND NOT rolcreatedb AND NOT rolreplication AND NOT rolbypassrls AND NOT rolinherit
		FROM pg_catalog.pg_roles WHERE rolname=current_user`, login, database).Scan(&trusted)
	if err != nil || !trusted {
		db.Close()
		return nil, errNativeDatabase
	}
	return db, nil
}

func nativeDBRoles(ctx context.Context, journal, directory *sql.DB) error {
	for _, probe := range []struct {
		db    *sql.DB
		query string
	}{
		{directory, `SELECT has_table_privilege(current_user,'public.compute_service_identities','SELECT')
			AND has_table_privilege(current_user,'public.compute_service_project_grants','SELECT')
			AND NOT has_any_column_privilege(current_user,'public.compute_service_identities','UPDATE,INSERT')
			AND NOT has_any_column_privilege(current_user,'public.compute_service_project_grants','UPDATE,INSERT')
			AND NOT has_table_privilege(current_user,'public.compute_service_identities','DELETE,TRUNCATE')
			AND NOT has_table_privilege(current_user,'public.compute_service_project_grants','DELETE,TRUNCATE')
			AND NOT has_any_column_privilege(current_user,'public.compute_workloads','SELECT,INSERT,UPDATE')
			AND NOT has_any_column_privilege(current_user,'public.compute_allocations','SELECT,INSERT,UPDATE')
			AND NOT has_any_column_privilege(current_user,'public.compute_operations','SELECT,INSERT,UPDATE')
			AND NOT has_any_column_privilege(current_user,'public.compute_outbox_events','SELECT,INSERT,UPDATE')
			AND NOT has_schema_privilege(current_user,'public','CREATE')`},
		{journal, `SELECT NOT has_column_privilege(current_user,'public.compute_service_identities','status','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_service_identities','service_name','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_service_identities','tenant_id','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_service_identities','spiffe_id','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_service_identities','not_before','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_service_identities','expires_at','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_service_project_grants','status','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_service_project_grants','project_id','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_service_project_grants','tenant_id','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_service_project_grants','spiffe_id','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_service_project_grants','not_before','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_service_project_grants','expires_at','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_service_project_grants','granted_by','UPDATE')
			AND NOT has_any_column_privilege(current_user,'public.compute_service_identities','INSERT')
			AND NOT has_any_column_privilege(current_user,'public.compute_service_project_grants','INSERT')
			AND NOT has_table_privilege(current_user,'public.compute_service_identities','DELETE,TRUNCATE')
			AND NOT has_table_privilege(current_user,'public.compute_service_project_grants','DELETE,TRUNCATE')
			AND NOT has_column_privilege(current_user,'public.compute_providers','state','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_providers','capability_digest','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_providers','provider_id','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_providers','cluster_scope','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_providers','adapter_source','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_providers','adapter_version','UPDATE')
			AND NOT has_any_column_privilege(current_user,'public.compute_providers','INSERT')
			AND NOT has_table_privilege(current_user,'public.compute_providers','DELETE,TRUNCATE')
			AND NOT has_column_privilege(current_user,'public.compute_outbox_events','payload','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_outbox_events','event_type','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_outbox_events','aggregate_id','UPDATE')
			AND NOT has_column_privilege(current_user,'public.compute_outbox_events','tenant_id','UPDATE')
			AND NOT has_schema_privilege(current_user,'public','CREATE')
			AND EXISTS(SELECT 1 FROM public.schema_migrations WHERE version=30 AND name='0030_accepted_operation_caller.sql' AND checksum='4cd8b3aa415c5ef0b44d3b69bcfd82a924597edb527e84e61c2d813de00871da')`},
	} {
		var ok bool
		if err := probe.db.QueryRowContext(ctx, probe.query).Scan(&ok); err != nil || !ok {
			return errNativeDatabase
		}
	}
	return nil
}

func runNativeBatch(ctx context.Context, path string, logger *slog.Logger) error {
	c, err := loadNativeConfig(path)
	if err != nil || c.validate() != nil {
		return errNativeConfig
	}
	j, err := readPoolDBSecret(c.JournalDSNFile, c.JournalLogin, c.Database)
	if err != nil {
		return errNativeDatabase
	}
	d, err := readPoolDBSecret(c.DirectoryDSNFile, c.DirectoryLogin, c.Database)
	if err != nil {
		return errNativeDatabase
	}
	b, err := readPoolDBSecret(c.BindingDSNFile, "ccp_kueue_job_binding", c.Database)
	if err != nil {
		return errNativeDatabase
	}
	if j.endpoint != d.endpoint || j.endpoint != b.endpoint || os.SameFile(j.info, d.info) || os.SameFile(j.info, b.info) || os.SameFile(d.info, b.info) {
		return errNativeDatabase
	}
	boot, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	jdb, err := openNativeDB(boot, j.dsn, c.JournalLogin, c.Database)
	if err != nil {
		return err
	}
	defer jdb.Close()
	ddb, err := openNativeDB(boot, d.dsn, c.DirectoryLogin, c.Database)
	if err != nil {
		return err
	}
	defer ddb.Close()
	if err := nativeDBRoles(boot, jdb, ddb); err != nil {
		return err
	}
	repo, err := postgres.NewRepository(jdb)
	if err != nil {
		return errNativeDatabase
	}
	directory, err := postgres.NewRepository(ddb)
	if err != nil {
		return errNativeDatabase
	}
	bindings, bdb, err := provider.OpenDurablePostgresKueueJobBindingStore(boot, b.dsn)
	if err != nil {
		return errNativeDatabase
	}
	defer bdb.Close()
	if _, err := repo.ListNativeBatchWakeups(boot, c.Grant, "", 1); err != nil {
		return errNativeDatabase
	}
	reg, err := repo.GetProvider(boot, c.Grant.ProviderID)
	if err != nil || reg.CapabilityDigest != c.Grant.CapabilityDigest {
		return errNativeDatabase
	}
	route, err := provider.NewServiceAccountKueueV1Beta2QueueCandidate(c.APIURL, c.APICAFile, c.RouteTokenFile)
	if err != nil {
		return errNativeAdmission
	}
	if err := provider.CheckNativeBatchKubernetesRoles(boot, c.APIURL, c.APICAFile, c.WriterTokenFile, c.RouteTokenFile, c.Class, c.Admission); err != nil {
		return errNativeAdmission
	}
	observation, err := route.ReadRouteCandidate(boot, c.Class.Route)
	if err != nil {
		return errNativeAdmission
	}
	if err := route.CheckNativeBatchAdmission(boot, c.Class, c.Admission); err != nil {
		return errNativeAdmission
	}
	if err := provider.ProbeNativeBatchAdmission(boot, c.APIURL, c.APICAFile, c.WriterTokenFile, c.Class, observation); err != nil {
		return errNativeAdmission
	}
	dispatcher, err := recovery.NewGuardedNativeBatchDispatcher(boot, repo, c.Grant, c.Class, route, c.APIURL, c.APICAFile, c.WriterTokenFile, bindings, c.Admission)
	if err != nil {
		return errNativeAdmission
	}
	deps, err := httpapi.NativeBatchWorkloadDependencies(c.Grant, c.Class, repo, directory)
	if err != nil {
		return errNativeConfig
	}
	deps.Read.Observer = dispatcher
	cert, err := nativeFile(c.ServerCertFile, 1<<20)
	if err != nil {
		return errNativeTLS
	}
	key, err := nativeFile(c.ServerKeyFile, 1<<20)
	if err != nil {
		return errNativeTLS
	}
	ca, err := nativeFile(c.ClientCAFile, 1<<20)
	if err != nil {
		return errNativeTLS
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return errNativeTLS
	}
	opts := httpapi.WorkloadMTLSOptions{CertificatePEM: cert, PrivateKeyPEM: key, ClientRoots: roots, TrustDomain: c.TrustDomain}
	var ready atomic.Bool
	if _, err := httpapi.NewWorkloadMTLSServer(&ready, deps, opts); err != nil {
		return errNativeTLS
	}
	ln, err := net.Listen("tcp", c.ListenAddress)
	if err != nil {
		return errNativeTLS
	}
	defer ln.Close()
	cancel()
	service, stop := context.WithCancel(ctx)
	defer stop()
	workerDone := make(chan error, 1)
	serverDone := make(chan error, 1)
	owner := fmt.Sprintf("native-batch-%d-%d", os.Getpid(), time.Now().UnixNano())
	go func() {
		workerDone <- dispatcher.RunNativeSweep(service, recovery.NativeBatchSweepConfig{Owner: owner, LeaseTTL: time.Minute, PageTimeout: 45 * time.Second, Interval: time.Second, PageSize: 16}, func(results []recovery.NativeBatchSweepResult, pageErr error) {
			if service.Err() != nil {
				return
			}
			failures := 0
			for _, v := range results {
				if v.Err != nil {
					failures++
					continue
				}
				logger.Info("native batch reconciled", "status", string(v.Operation.Status))
			}
			if pageErr != nil || failures > 0 {
				logger.Warn("native batch page incomplete", "event_failures", failures)
			}
		})
	}()
	ready.Store(true)
	logger.Info("native batch development listener ready", "addr", ln.Addr().String())
	go func() { serverDone <- httpapi.ServeWorkloadMTLS(service, ln, &ready, deps, opts) }()
	var workerErr, serverErr error
	select {
	case <-ctx.Done():
		ready.Store(false)
		stop()
		workerErr = <-workerDone
		serverErr = <-serverDone
	case workerErr = <-workerDone:
		ready.Store(false)
		stop()
		serverErr = <-serverDone
	case serverErr = <-serverDone:
		ready.Store(false)
		stop()
		workerErr = <-workerDone
	}
	if errors.Is(workerErr, context.Canceled) {
		workerErr = nil
	}
	return errors.Join(workerErr, serverErr)
}

func nativeBatchFailureCode(err error) string {
	switch {
	case errors.Is(err, errNativeConfig):
		return "INVALID_CONFIGURATION"
	case errors.Is(err, errNativeDatabase):
		return "DATABASE_AUTHORITY_UNAVAILABLE"
	case errors.Is(err, errNativeAdmission):
		return "KUBERNETES_ROUTE_OR_ADMISSION_UNAVAILABLE"
	case errors.Is(err, errNativeTLS):
		return "TLS_OR_LISTENER_UNAVAILABLE"
	default:
		return "SERVICE_STOPPED"
	}
}
