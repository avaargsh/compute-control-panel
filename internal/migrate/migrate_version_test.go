package migrate

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
)

// A minimal database/sql boundary double proves that a failed version
// preflight cannot reach the migration lock, ledger, or transaction.
func TestApplyVersionPreflight(t *testing.T) {
	probeErr := errors.New("version probe failed")
	stopErr := errors.New("stop at migration lock")
	for _, tc := range []struct {
		name     string
		version  driver.Value
		queryErr error
		want     string
		wantExec bool
	}{
		{name: "PG15 rejected", version: int64(150015), want: "PostgreSQL 16 or newer is required"},
		{name: "PG16 boundary accepted", version: int64(160000), want: stopErr.Error(), wantExec: true},
		{name: "PG17 accepted", version: int64(170000), want: stopErr.Error(), wantExec: true},
		{name: "version query failure", queryErr: probeErr, want: "read PostgreSQL server version"},
		{name: "invalid version", version: "invalid", want: "read PostgreSQL server version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := &versionProbeConn{version: tc.version, queryErr: tc.queryErr, stopErr: stopErr}
			db := sql.OpenDB(versionProbeConnector{conn: conn})
			defer db.Close()
			done, err := Apply(context.Background(), db, []Migration{{Version: 1, Name: "0001_a.sql", SQL: "CREATE TABLE a (id INT)"}})
			if len(done) != 0 || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Apply returned %v, %v; want no migration and %q", done, err, tc.want)
			}
			if tc.queryErr != nil && !errors.Is(err, tc.queryErr) {
				t.Fatalf("version probe error not preserved: %v", err)
			}
			if conn.queries != 1 || conn.begins != 0 {
				t.Fatalf("unexpected queries=%d transactions=%d", conn.queries, conn.begins)
			}
			if tc.wantExec {
				if conn.execs != 1 || !strings.Contains(conn.lastExec, "pg_advisory_lock") || !errors.Is(err, stopErr) {
					t.Fatalf("supported version did not reach advisory lock: %d %q %v", conn.execs, conn.lastExec, err)
				}
			} else if conn.execs != 0 {
				t.Fatalf("failed preflight reached SQL execution: %q", conn.lastExec)
			}
		})
	}
}

type versionProbeConnector struct{ conn *versionProbeConn }

func (c versionProbeConnector) Connect(context.Context) (driver.Conn, error) { return c.conn, nil }
func (c versionProbeConnector) Driver() driver.Driver                        { return c }
func (c versionProbeConnector) Open(string) (driver.Conn, error)             { return c.conn, nil }

type versionProbeConn struct {
	version                driver.Value
	queryErr, stopErr      error
	queries, execs, begins int
	lastExec               string
}

func (c *versionProbeConn) Close() error { return nil }
func (c *versionProbeConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected Prepare")
}
func (c *versionProbeConn) Begin() (driver.Tx, error) {
	c.begins++
	return nil, errors.New("unexpected Begin")
}
func (c *versionProbeConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.queries++
	if !strings.Contains(query, "server_version_num") {
		return nil, errors.New("unexpected query")
	}
	if c.queryErr != nil {
		return nil, c.queryErr
	}
	return &versionProbeRows{value: c.version}, nil
}
func (c *versionProbeConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.execs++
	c.lastExec = query
	return nil, c.stopErr
}

type versionProbeRows struct {
	value driver.Value
	read  bool
}

func (r *versionProbeRows) Columns() []string { return []string{"server_version_num"} }
func (r *versionProbeRows) Close() error      { return nil }
func (r *versionProbeRows) Next(dest []driver.Value) error {
	if r.read {
		return io.EOF
	}
	r.read = true
	dest[0] = r.value
	return nil
}
