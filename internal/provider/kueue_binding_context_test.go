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

func TestDRAHistoricalCandidateLookupContextPropagation(t *testing.T) {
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
			_, private := unprepareTestAuthority()
			event := unprepareTestReceipt(private).Event
			db := sql.OpenDB(pinContextConnector{query: func(queryCtx context.Context, _ string, args []driver.NamedValue) (driver.Rows, error) {
				calls++
				if len(args) != 6 || args[0].Value != event.ClaimNamespace || args[1].Value != "tenant-a" || args[2].Value != "provider-a" || args[3].Value != event.ClaimName || args[4].Value != event.ClaimUID || args[5].Value != event.PodUID {
					t.Fatal("receipt lookup lost independently selected scope")
				}
				actual, ok := queryCtx.Deadline()
				if !ok || (hasDeadline && !actual.Equal(deadline)) || (!hasDeadline && (time.Until(actual) <= 0 || time.Until(actual) > kueueBindingQueryTimeout)) {
					t.Fatalf("wrong receipt lookup deadline %v, caller deadline %v", actual, deadline)
				}
				if name == "caller cancellation" {
					cancel()
					if queryCtx.Err() != context.Canceled {
						t.Fatal("caller cancellation not propagated to receipt lookup")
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
			got, err := ResolveDRAHistoricalCandidate(ctx, "tenant-a", "provider-a", event, store.GetPreDeleteDRASnapshotForReceipt,
				func(context.Context, KueuePreDeleteDRASnapshot) (ReleaseEvidenceCandidate, error) {
					t.Fatal("failed lookup reached downstream evidence loading")
					return ReleaseEvidenceCandidate{}, nil
				})
			want, wantCalls := sentinel, 1
			if name != "store cap" {
				want = context.Canceled
			}
			if name == "already cancelled" {
				wantCalls = 0
			}
			if !errors.Is(err, want) || got.PreDeleteSnapshot != nil || got.ExpectedAllocationID != "" || calls != wantCalls {
				t.Fatalf("unexpected failed lookup result: err=%v calls=%d", err, calls)
			}
		})
	}
}

// A real PostgreSQL relation lock demonstrates that a canceled historical
// receipt request does not hold a database connection until the store cap.
func TestGetPreDeleteDRASnapshotForReceiptCancellationWhileBlockedPostgres(t *testing.T) {
	admin := openProviderPostgresDB(t)
	reader := openProviderPostgresDB(t)
	reader.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	appName := kueueTestIdent(t, "ccp_dra_lookup_cancel_")
	if _, err := reader.ExecContext(ctx, `SELECT pg_catalog.set_config('application_name',$1,false)`, appName); err != nil {
		t.Fatal(err)
	}
	store, err := NewPostgresKueueJobBindingStore(reader)
	if err != nil {
		t.Fatal(err)
	}
	create := uniqueKueueRequest(t)
	const namespace = "tenant-a"
	jobName, jobUID := "job-"+create.OperationID, "uid-"+create.OperationID
	remove := preDeleteDeleteRequest(create, namespace, jobName, jobUID)
	if err := store.PutCreatePin(namespace, create, jobName, jobUID); err != nil {
		t.Fatal(err)
	}
	want, err := store.PutPreDeleteDRASnapshot(namespace, remove, preDeleteSnapshotFixture(create, remove, namespace, jobName, jobUID))
	if err != nil {
		t.Fatal(err)
	}
	event := receiptSnapshotLookupEvent(want)
	hold, err := admin.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback()
	if _, err := hold.ExecContext(ctx, `LOCK TABLE public.kueue_job_pre_delete_dra_snapshots IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	requestCtx, cancelRequest := context.WithCancel(ctx)
	defer cancelRequest()
	type outcome struct {
		pin   KueuePreDeleteDRASnapshot
		found bool
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		pin, found, err := store.GetPreDeleteDRASnapshotForReceipt(requestCtx, create.TenantID, create.ProviderID, event)
		done <- outcome{pin, found, err}
	}()
	poll := time.NewTicker(30 * time.Millisecond)
	defer poll.Stop()
	for {
		var blocked bool
		if err := admin.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_catalog.pg_stat_activity WHERE application_name=$1
			AND wait_event_type='Lock' AND query LIKE '%FROM public.kueue_job_pre_delete_dra_snapshots%')`, appName).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case got := <-done:
			t.Fatalf("receipt lookup completed before the observed PostgreSQL lock: found=%t err=%v", got.found, got.err)
		case <-ctx.Done():
			t.Fatalf("receipt lookup never reached PostgreSQL lock wait: %v", ctx.Err())
		case <-poll.C:
		}
	}
	cancelRequest()
	// Keep the lock held: returning while it remains held proves that the
	// query observed the caller cancellation rather than merely resuming.
	select {
	case got := <-done:
		if got.found || got.pin.Digest != "" || !errors.Is(got.err, context.Canceled) {
			t.Fatalf("canceled receipt lookup returned historical evidence: found=%t err=%v", got.found, got.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("receipt lookup ignored cancellation while blocked in PostgreSQL")
	}
	if err := hold.Rollback(); err != nil {
		t.Fatal(err)
	}
	got, found, err := store.GetPreDeleteDRASnapshotForReceipt(ctx, create.TenantID, create.ProviderID, event)
	if err != nil || !found || got.Digest != want.Digest {
		t.Fatalf("lookup did not recover after cancellation: found=%t err=%v", found, err)
	}
	t.Log("dra_receipt_lookup_cancel=PASS postgres=real lock_wait=observed caller_cancel=propagated history=preserved")
}
