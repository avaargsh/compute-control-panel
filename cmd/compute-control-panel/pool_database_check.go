package main

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

const maxPoolDSNSize = 8192

var (
	errPoolDBConfig = errors.New("pool database preflight: invalid configuration or credential file")
	errPoolDBDenied = errors.New("pool database preflight: database connection or authority denied")
)

type poolDBConfig struct {
	identityFile, readerFile   string
	identityLogin, readerLogin string
	database, hostRoutes       string
}

func poolDBConfigFromEnv() poolDBConfig {
	return poolDBConfig{
		identityFile:  os.Getenv("CCP_POOL_IDENTITY_DSN_FILE"),
		readerFile:    os.Getenv("CCP_POOL_READER_DSN_FILE"),
		identityLogin: os.Getenv("CCP_POOL_IDENTITY_LOGIN"),
		readerLogin:   os.Getenv("CCP_POOL_READER_LOGIN"),
		database:      os.Getenv("CCP_POOL_DATABASE"),
		hostRoutes:    os.Getenv("CCP_POOL_HOST_ROUTES"),
	}
}

type poolDBSecret struct {
	dsn, endpoint string
	info          os.FileInfo
}

// Credential files and their parent directories are operator-controlled.
// Stat follows projected Kubernetes Secret links; the opened regular file
// must match the inspected file. Never include file paths or DSNs in errors.
func readPoolDBSecret(path, login, database string) (poolDBSecret, error) {
	deny := func() (poolDBSecret, error) { return poolDBSecret{}, errPoolDBConfig }
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return deny()
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxPoolDSNSize {
		return deny()
	}
	f, err := os.Open(path)
	if err != nil {
		return deny()
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return deny()
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxPoolDSNSize+1))
	if err != nil || len(raw) > maxPoolDSNSize {
		return deny()
	}
	dsn := strings.TrimSpace(string(raw))
	if strings.ContainsAny(dsn, "\r\n\x00") {
		return deny()
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") ||
		u.User == nil || u.User.Username() != login || u.Hostname() == "" ||
		u.Path != "/"+database || u.Fragment != "" {
		return deny()
	}
	params, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(params["sslmode"]) != 1 {
		return deny()
	}
	// Prevent URL options from redirecting the intended endpoint or
	// substituting the user/database. TLS is mandatory outside local CI.
	for _, key := range []string{"host", "hostaddr", "port", "dbname", "database", "user", "service", "password"} {
		if params.Has(key) {
			return deny()
		}
	}
	mode := params.Get("sslmode")
	if mode != "verify-full" && !(mode == "disable" && u.Hostname() == "127.0.0.1") {
		return deny()
	}
	return poolDBSecret{dsn: dsn, endpoint: u.Host, info: opened}, nil
}

// runPoolDBCheck performs the existing paired login checks without mounting
// routes, provisioning roles or applying migrations. A common endpoint and
// current database name are configuration checks, not cluster attestation.
func runPoolDBCheck(ctx context.Context, cfg poolDBConfig) error {
	for _, value := range []string{cfg.identityLogin, cfg.readerLogin, cfg.database} {
		if value == "" || value != strings.TrimSpace(value) {
			return errPoolDBConfig
		}
	}
	if cfg.identityLogin == cfg.readerLogin ||
		(cfg.hostRoutes != "required" && cfg.hostRoutes != "not-required") {
		return errPoolDBConfig
	}
	identity, err := readPoolDBSecret(cfg.identityFile, cfg.identityLogin, cfg.database)
	if err != nil {
		return err
	}
	reader, err := readPoolDBSecret(cfg.readerFile, cfg.readerLogin, cfg.database)
	if err != nil {
		return err
	}
	if identity.endpoint != reader.endpoint || os.SameFile(identity.info, reader.info) {
		return errPoolDBConfig
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	identityDB, err := sql.Open("pgx", identity.dsn)
	if err != nil {
		return errPoolDBDenied
	}
	defer identityDB.Close()
	readerDB, err := sql.Open("pgx", reader.dsn)
	if err != nil {
		return errPoolDBDenied
	}
	defer readerDB.Close()
	for _, db := range []*sql.DB{identityDB, readerDB} {
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
		var trusted bool
		err := db.QueryRowContext(ctx, `
			SELECT pg_catalog.current_database() = $1
			  AND pg_catalog.current_setting('server_version_num')::integer >= 160000
		`, cfg.database).Scan(&trusted)
		if err != nil || !trusted {
			return errPoolDBDenied
		}
	}
	if err := postgres.CheckPoolReadDeployment(ctx, identityDB, readerDB,
		cfg.identityLogin, cfg.readerLogin, cfg.hostRoutes == "required"); err != nil {
		return errPoolDBDenied
	}
	return nil
}
