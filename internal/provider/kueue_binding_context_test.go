package provider

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"
	"time"
)

type pinContextConnector struct {
	query func(context.Context, string, []driver.NamedValue) (driver.Rows, error)
}

func (c pinContextConnector) Connect(context.Context) (driver.Conn, error) {
	return pinContextConn{c.query}, nil
}
func (c pinContextConnector) Driver() driver.Driver { return pinContextDriver{} }

type pinContextDriver struct{}

func (pinContextDriver) Open(string) (driver.Conn, error) { return nil, errors.New("use connector") }

type pinContextConn struct {
	query func(context.Context, string, []driver.NamedValue) (driver.Rows, error)
}

func (c pinContextConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected prepare")
}
func (c pinContextConn) Close() error              { return nil }
func (c pinContextConn) Begin() (driver.Tx, error) { return nil, errors.New("unexpected transaction") }
func (c pinContextConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.query(ctx, query, args)
}

func TestKueueCreatePinContextPropagation(t *testing.T) {
	for _, name := range []string{"caller cancellation", "store cap", "already cancelled"} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var cancel context.CancelFunc
			if name == "store cap" {
				ctx, cancel = context.WithCancel(ctx)
			} else {
				ctx, cancel = context.WithTimeout(ctx, time.Second)
			}
			defer cancel()
			deadline, hasDeadline := ctx.Deadline()
			calls := 0
			sentinel := errors.New("fixture query failure")
			db := sql.OpenDB(pinContextConnector{query: func(queryCtx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
				calls++
				if query != selectKueueCreatePinSQL || len(args) != 3 || args[0].Value != "ns" || args[1].Value != "tenant" || args[2].Value != "op" {
					t.Fatal("unexpected pin query")
				}
				actual, ok := queryCtx.Deadline()
				if !ok || (hasDeadline && !actual.Equal(deadline)) || (!hasDeadline && (time.Until(actual) <= 0 || time.Until(actual) > kueueBindingQueryTimeout)) {
					t.Fatalf("wrong query deadline %v", actual)
				}
				if name == "caller cancellation" {
					cancel()
					if queryCtx.Err() != context.Canceled {
						t.Fatal("caller cancellation not propagated")
					}
					return nil, queryCtx.Err()
				}
				return nil, sentinel
			}})
			defer db.Close()
			store, err := NewPostgresKueueJobBindingStore(db)
			if err != nil {
				t.Fatal(err)
			}
			if name == "already cancelled" {
				cancel()
			}
			got, found, err := store.GetCreatePinContext(ctx, "ns", Request{TenantID: "tenant", OperationID: "op"})
			want := sentinel
			wantCalls := 1
			if name != "store cap" {
				want = context.Canceled
			}
			if name == "already cancelled" {
				wantCalls = 0
			}
			if !errors.Is(err, want) || found || got != (KueueCreatePin{}) || calls != wantCalls {
				t.Fatalf("got=%+v found=%t err=%v calls=%d", got, found, err, calls)
			}
		})
	}
}
