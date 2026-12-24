package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// Exercise the existing unmounted handler over actual TLS 1.3 with a distinct
// execute-only PostgreSQL login. All administrative writes provision disposable
// fixtures; no production listener, enrollment authority or GPU proof is added.
func TestHostSessionIngressRestrictedPostgresLifecycle(t *testing.T) {
	testHostSessionIngressRestrictedPostgresLifecycle(t, false, false, false)
}

func TestHostSessionIngressDualPostgresRuntimeLifecycle(t *testing.T) {
	if os.Getenv("CCP_DISPOSABLE_HOST_CRL_TEST") != "1" {
		t.Skip("explicit disposable dual PostgreSQL acceptance required")
	}
	testHostSessionIngressRestrictedPostgresLifecycle(t, true, false, false)
}

func TestHostSessionListenerDualPostgresLifecycle(t *testing.T) {
	if os.Getenv("CCP_DISPOSABLE_HOST_CRL_TEST") != "1" {
		t.Skip("explicit disposable dual PostgreSQL acceptance required")
	}
	testHostSessionIngressRestrictedPostgresLifecycle(t, true, true, false)
}

func TestHostSessionListenerNetworkAnchorDualPostgres(t *testing.T) {
	if os.Getenv("CCP_DISPOSABLE_HOST_CRL_TEST") != "1" {
		t.Skip("explicit disposable dual PostgreSQL acceptance required")
	}
	testHostSessionIngressRestrictedPostgresLifecycle(t, true, true, true)
}

func testHostSessionIngressRestrictedPostgresLifecycle(t *testing.T, dual, managed, network bool) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not configured; disposable PostgreSQL required")
	}
	writerURL, err := url.Parse(dsn)
	if err != nil || writerURL.Scheme == "" || writerURL.Host == "" {
		t.Fatal("disposable PostgreSQL URL required")
	}
	writerURL.User = url.UserPassword("ccp_host_session_writer", "host-session-ci-only")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open disposable administrative database")
	}
	t.Cleanup(func() { _ = admin.Close() })
	adminRepo, err := postgres.NewRepository(admin)
	if err != nil {
		t.Fatal(err)
	}
	suffix := providerManagementTestSuffix(t)
	provision := func(label string) hostidentity.Binding {
		t.Helper()
		host := "host-ingress-" + label + "-" + suffix
		b := hostidentity.Binding{
			HostID: host, ProviderID: "provider-" + host, ClusterScope: "cluster-" + host,
			NodeUID: "node-uid-" + host, Subject: "spiffe://ccp.example/host/" + host,
		}
		if _, created, err := adminRepo.RegisterProvider(ctx, postgres.ProviderRegistration{
			ProviderID: b.ProviderID, ClusterScope: b.ClusterScope, AdapterSource: "kubernetes",
			AdapterVersion: "v1", CapabilityDigest: "sha256:" + strings.Repeat("a", 64),
		}); err != nil || !created {
			t.Fatalf("register disposable Provider: created=%t err=%v", created, err)
		}
		if _, err := admin.ExecContext(ctx, `INSERT INTO public.compute_host_identity_bindings
			(host_id,provider_id,cluster_scope,node_uid,subject) VALUES ($1,$2,$3,$4,$5)`,
			b.HostID, b.ProviderID, b.ClusterScope, b.NodeUID, b.Subject); err != nil {
			t.Fatal(err)
		}
		if _, err := admin.ExecContext(ctx, `INSERT INTO public.compute_host_identity_subject_grants
			(subject,tenant_id,service_name,host_id,provider_id,cluster_scope,node_uid)
			VALUES ($1,$2,'compute-host-agent',$3,$4,$5,$6)`,
			b.Subject, "tenant-"+host, b.HostID, b.ProviderID, b.ClusterScope, b.NodeUID); err != nil {
			t.Fatal(err)
		}
		return b
	}
	first, other := provision("first"), provision("other")

	openWriter := func() (*sql.DB, *postgres.Repository) {
		t.Helper()
		db, err := sql.Open("pgx", writerURL.String())
		if err != nil {
			t.Fatal("open dedicated HostSession writer")
		}
		t.Cleanup(func() { _ = db.Close() })
		db.SetMaxOpenConns(1)
		var sessionUser, currentUser string
		if err := db.QueryRowContext(ctx, "SELECT session_user,current_user").Scan(&sessionUser, &currentUser); err != nil ||
			sessionUser != "ccp_host_session_writer" || currentUser != sessionUser {
			t.Fatal("expected restricted HostSession writer LOGIN")
		}
		for _, statement := range []string{
			"SELECT session_id FROM public.compute_host_sessions",
			"SELECT digest FROM public.compute_host_session_heartbeats",
			"SELECT subject FROM public.compute_host_identity_subject_grants",
			"DELETE FROM public.compute_host_session_heartbeats WHERE false",
			"SET ROLE ccp_host_session_guard_owner",
		} {
			_, err := db.ExecContext(ctx, statement)
			var state interface{ SQLState() string }
			if !errors.As(err, &state) || state.SQLState() != "42501" {
				t.Fatalf("writer did not deny %q: %v", statement, err)
			}
		}
		if _, err := postgres.NewCheckedHostSessionRepository(ctx, admin); err == nil {
			t.Fatal("startup accepted administrative HostSession connection")
		}
		repo, err := postgres.NewCheckedHostSessionRepository(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		return db, repo
	}
	authority := newHostCredentialAuthority(t)
	firstCert := authority.issue(t, first.Subject, 2)
	otherCert := authority.issue(t, other.Subject, 3)
	unknownCert := authority.issue(t, "spiffe://ccp.example/host/unknown-"+suffix, 4)
	workloadCert := authority.issue(t, "spiffe://ccp.example/ns/test/sa/host", 5)
	newHandler := func(repo *postgres.Repository) http.Handler {
		t.Helper()
		handler, err := NewHostSessionIngressHandler(HostSessionIngressDependencies{
			HostTrustRoots: authority.roots, HostTrustDomain: "ccp.example",
			HostRevocationCRLs: [][]byte{authority.crlDER}, HostRevocationIssuerCertificates: []*x509.Certificate{authority.ca},
			Now: time.Now, Repository: repo,
		})
		if err != nil {
			t.Fatal(err)
		}
		return handler
	}
	requireReusedConnection := false
	post := func(client *http.Client, serverURL, path, key, body string, wantStatus int, wantCode string, dst any) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		// Caller-supplied forwarding identity must never select a DB subject.
		req.Header.Set("X-Forwarded-Client-Cert", other.Subject)
		var reused atomic.Bool
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) { reused.Store(info.Reused) },
		}))
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if requireReusedConnection && !reused.Load() {
			t.Fatal("expected existing TLS connection after CRL refresh")
		}
		if resp.StatusCode != wantStatus || resp.TLS == nil || resp.TLS.Version != tls.VersionTLS13 ||
			resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: HTTP %d, want %d (verified TLS 1.3 and no-store required)", path, resp.StatusCode, wantStatus)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if err != nil {
			t.Fatal(err)
		}
		if wantCode != "" {
			var e workloadAPIError
			if err := json.Unmarshal(raw, &e); err != nil || e.Code != wantCode {
				t.Fatalf("%s: expected error code %s, got %q", path, wantCode, e.Code)
			}
			for _, private := range []string{first.Subject, other.Subject, first.NodeUID, other.NodeUID, "SQLSTATE", "compute_host_"} {
				if strings.Contains(string(raw), private) {
					t.Fatal("error response exposed private identity or database details")
				}
			}
		} else if dst != nil {
			if err := json.Unmarshal(raw, dst); err != nil {
				t.Fatal(err)
			}
		}
	}
	type session struct {
		Epoch     int64     `json:"epoch"`
		SessionID string    `json:"session_id"`
		IssuedAt  time.Time `json:"issued_at"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	type heartbeat struct {
		Disposition hostidentity.Disposition `json:"disposition"`
		RecordedAt  time.Time                `json:"recorded_at"`
	}
	startBody := `{"expected_epoch":0,"ttl_seconds":120}`
	startKey := "ingress-start-" + suffix
	var original session
	writer, repo := openWriter()
	handler := newHandler(repo)
	server, client := startHostSessionIngressTLSServer(t, handler, authority.roots, &firstCert)
	post(client, server.URL, hostSessionStartPath, startKey, startBody, http.StatusCreated, "", &original)
	if original.Epoch != 1 || !strings.HasPrefix(original.SessionID, "hs_") ||
		original.IssuedAt.IsZero() || original.ExpiresAt.Sub(original.IssuedAt) != 120*time.Second {
		t.Fatal("unexpected durable session")
	}
	hbBody := fmt.Sprintf(`{"epoch":1,"session_id":%q,"sequence":1,"agent_version":"fixture-v1"}`, original.SessionID)
	var accepted heartbeat
	post(client, server.URL, hostHeartbeatPath, "", hbBody, http.StatusAccepted, "", &accepted)
	if accepted.Disposition != hostidentity.Accept || accepted.RecordedAt.Before(original.IssuedAt) ||
		!accepted.RecordedAt.Before(original.ExpiresAt) {
		t.Fatal("expected accepted database-clock heartbeat")
	}
	// Same trust roots are not sufficient: another valid host without a grant
	// or a workload URI cannot issue a session.
	for _, tc := range []struct {
		cert   tls.Certificate
		status int
		code   string
	}{
		{unknownCert, http.StatusForbidden, "HOST_DENIED"},
		{workloadCert, http.StatusUnauthorized, "HOST_UNAUTHENTICATED"},
	} {
		rejectedServer, rejectedClient := startHostSessionIngressTLSServer(t, handler, authority.roots, &tc.cert)
		post(rejectedClient, rejectedServer.URL, hostSessionStartPath, startKey+"-denied", startBody, tc.status, tc.code, nil)
		rejectedServer.Close()
	}
	otherServer, otherClient := startHostSessionIngressTLSServer(t, handler, authority.roots, &otherCert)
	var otherSession session
	// An active foreign grant cannot replay a global start request key.
	post(otherClient, otherServer.URL, hostSessionStartPath, startKey, startBody, http.StatusConflict, "HOST_SESSION_CONFLICT", nil)
	post(otherClient, otherServer.URL, hostSessionStartPath, startKey+"-other", startBody, http.StatusCreated, "", &otherSession)
	if otherSession.SessionID == original.SessionID {
		t.Fatal("distinct host reused session ID")
	}
	post(otherClient, otherServer.URL, hostHeartbeatPath, "", hbBody, http.StatusConflict, "HOST_SESSION_CONFLICT", nil)
	otherServer.Close()

	// Simulate lost responses and ingress restart: close original server and
	// physical SQL connection, then replay the same logical requests.
	server.Close()
	client.CloseIdleConnections()
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	_, repo = openWriter()
	handler = newHandler(repo)
	server, client = startHostSessionIngressTLSServer(t, handler, authority.roots, &firstCert)
	var replay session
	post(client, server.URL, hostSessionStartPath, startKey, startBody, http.StatusCreated, "", &replay)
	if replay.Epoch != original.Epoch || replay.SessionID != original.SessionID ||
		!replay.IssuedAt.Equal(original.IssuedAt) || !replay.ExpiresAt.Equal(original.ExpiresAt) {
		t.Fatal("session replay did not return original durable fence")
	}
	var repeated heartbeat
	reordered := fmt.Sprintf(`{"sequence":1,"agent_version":"fixture-v1","session_id":%q,"epoch":1}`, original.SessionID)
	post(client, server.URL, hostHeartbeatPath, "", reordered, http.StatusOK, "", &repeated)
	if repeated.Disposition != hostidentity.Replay || !repeated.RecordedAt.Equal(accepted.RecordedAt) {
		t.Fatal("heartbeat replay refreshed or replaced original receipt")
	}
	post(client, server.URL, hostHeartbeatPath, "", strings.Replace(hbBody, "fixture-v1", "fixture-v2", 1),
		http.StatusConflict, "HOST_SESSION_CONFLICT", nil)
	post(client, server.URL, hostSessionStartPath, startKey, `{"expected_epoch":0,"ttl_seconds":121}`,
		http.StatusConflict, "HOST_SESSION_CONFLICT", nil)

	// Compare the durable tuple and digest independently with the HTTP responses.
	verifyRows := func() {
		t.Helper()
		var nSessions, nReceipts, otherReceipts int
		if err := admin.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM public.compute_host_sessions WHERE host_id=$1),
			(SELECT count(*) FROM public.compute_host_session_heartbeats WHERE host_id=$1),
			(SELECT count(*) FROM public.compute_host_session_heartbeats WHERE host_id=$2)`, first.HostID, other.HostID).
			Scan(&nSessions, &nReceipts, &otherReceipts); err != nil || nSessions != 1 || nReceipts != 1 || otherReceipts != 0 {
			t.Fatalf("unexpected durable rows sessions=%d receipts=%d foreign=%d err=%v", nSessions, nReceipts, otherReceipts, err)
		}
		var stored hostidentity.Binding
		var persisted session
		var sequence int64
		var digest string
		var recordedAt time.Time
		if err := admin.QueryRowContext(ctx, `SELECT s.host_id,s.provider_id,s.cluster_scope,s.node_uid,s.subject,
			s.epoch,s.session_id,s.issued_at,s.expires_at,h.sequence,h.digest,h.recorded_at
			FROM public.compute_host_sessions s JOIN public.compute_host_session_heartbeats h USING (host_id,epoch)
			WHERE s.host_id=$1`, first.HostID).Scan(&stored.HostID, &stored.ProviderID, &stored.ClusterScope, &stored.NodeUID, &stored.Subject,
			&persisted.Epoch, &persisted.SessionID, &persisted.IssuedAt, &persisted.ExpiresAt, &sequence, &digest, &recordedAt); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte("ccp:host-heartbeat:v1\x00" + hbBody))
		if stored != first || persisted.Epoch != original.Epoch || persisted.SessionID != original.SessionID ||
			!persisted.IssuedAt.Equal(original.IssuedAt) || !persisted.ExpiresAt.Equal(original.ExpiresAt) ||
			sequence != 1 || digest != "sha256:"+hex.EncodeToString(sum[:]) || !recordedAt.Equal(accepted.RecordedAt) {
			t.Fatal("durable binding, session or heartbeat differs from authenticated request")
		}
	}
	verifyRows()
	if _, err := admin.ExecContext(ctx, `UPDATE public.compute_host_identity_subject_grants
		SET revoked_at=pg_catalog.clock_timestamp(), revocation_reason='CI_REVOKED' WHERE subject=$1`, first.Subject); err != nil {
		t.Fatal(err)
	}
	post(client, server.URL, hostHeartbeatPath, "", hbBody, http.StatusForbidden, "HOST_DENIED", nil)
	post(client, server.URL, hostHeartbeatPath, "", strings.Replace(hbBody, `"sequence":1`, `"sequence":2`, 1),
		http.StatusForbidden, "HOST_DENIED", nil)
	post(client, server.URL, hostSessionStartPath, startKey, startBody, http.StatusForbidden, "HOST_DENIED", nil)
	verifyRows()
	// The different tenant/Provider/Node remains authorized after revocation.
	otherServer, otherClient = startHostSessionIngressTLSServer(t, handler, authority.roots, &otherCert)
	var otherAccepted heartbeat
	post(otherClient, otherServer.URL, hostHeartbeatPath, "",
		fmt.Sprintf(`{"epoch":1,"session_id":%q,"sequence":1,"agent_version":"fixture-v1"}`, otherSession.SessionID),
		http.StatusAccepted, "", &otherAccepted)
	if otherAccepted.Disposition != hostidentity.Accept || otherAccepted.RecordedAt.IsZero() {
		t.Fatal("revocation affected a separately authorized host")
	}
	var actions string
	if err := admin.QueryRowContext(ctx, `SELECT string_agg(action,',' ORDER BY event_id)
		FROM public.compute_host_identity_subject_grant_audit WHERE subject=$1`, first.Subject).Scan(&actions); err != nil || actions != "GRANTED,REVOKED" {
		t.Fatalf("expected immutable grant/revoke audit: %q err=%v", actions, err)
	}
	// The opted-in runtime mode must also reach the actual restricted writer
	// and deny subsequent requests on the same TLS connection after CRL refresh.
	var runtime *hostidentity.HostRevocationRuntime
	var runtimeReader *ingressRuntimeReader
	var dualFixture *ingressDualCRLFixture
	if dual {
		dualFixture = newIngressDualCRLFixture(t, ctx, authority, admin, network)
		runtime = dualFixture.runtime
	} else {
		runtime, runtimeReader = newIngressRevocationRuntime(t, authority)
	}
	if managed {
		l := startManagedDualHostSessionListener(t, ctx, HostSessionIngressDependencies{
			HostTrustRoots: authority.roots, HostTrustDomain: "ccp.example",
			HostRevocationRuntime: runtime, Now: time.Now, Repository: repo,
		})
		l.waitReady(t, ctx, true)
		trusted := l.client(t, otherCert)
		otherHB := fmt.Sprintf(`{"epoch":1,"session_id":%q,"sequence":1,"agent_version":"fixture-v1"}`, otherSession.SessionID)
		var replay session
		post(trusted, l.base, hostSessionStartPath, startKey+"-other", startBody, http.StatusCreated, "", &replay)
		var receipt heartbeat
		post(trusted, l.base, hostHeartbeatPath, "", otherHB, http.StatusOK, "", &receipt)
		if replay.SessionID != otherSession.SessionID || receipt.Disposition != hostidentity.Replay || !receipt.RecordedAt.Equal(otherAccepted.RecordedAt) {
			t.Fatal("managed listener changed durable replay")
		}

		if network {
			// An actual HTTPS response failure must close admission even
			// while both durable checkpoints still agree.
			dualFixture.anchorPaused.Store(true)
			l.waitReady(t, ctx, false)
			l.requireLive(t)
			requireReusedConnection = true
			post(trusted, l.base, hostSessionStartPath, startKey+"-other", startBody, http.StatusServiceUnavailable, "HOST_SESSION_UNAVAILABLE", nil)
			post(trusted, l.base, hostHeartbeatPath, "", strings.Replace(otherHB, `"sequence":1`, `"sequence":2`, 1), http.StatusServiceUnavailable, "HOST_SESSION_UNAVAILABLE", nil)
			requireReusedConnection = false
			dualFixture.anchorPaused.Store(false)
			l.waitReady(t, ctx, true)
			var restored heartbeat
			post(trusted, l.base, hostHeartbeatPath, "", otherHB, http.StatusOK, "", &restored)
			if restored.Disposition != hostidentity.Replay || !restored.RecordedAt.Equal(otherAccepted.RecordedAt) {
				t.Fatal("anchor HTTPS recovery changed durable receipt")
			}
		}

		now := time.Now()
		raw := authority.revocationList(t, now.Add(-time.Minute), now.Add(time.Hour), 3)
		dualFixture.publishOnly(t, ctx, raw)
		// No manual Refresh: the supervisor must observe the independently
		// committed anchor while the primary still serves the old revision.
		l.waitReady(t, ctx, false)
		l.requireLive(t)
		requireReusedConnection = true
		post(trusted, l.base, hostSessionStartPath, startKey+"-other", startBody, http.StatusServiceUnavailable, "HOST_SESSION_UNAVAILABLE", nil)
		post(trusted, l.base, hostHeartbeatPath, "", strings.Replace(otherHB, `"sequence":1`, `"sequence":2`, 1), http.StatusServiceUnavailable, "HOST_SESSION_UNAVAILABLE", nil)
		requireReusedConnection = false

		dualFixture.reconcileOnly(t, ctx)
		l.waitReady(t, ctx, true)
		requireReusedConnection = true
		post(trusted, l.base, hostSessionStartPath, startKey+"-other", startBody, http.StatusUnauthorized, "HOST_UNAUTHENTICATED", nil)
		post(trusted, l.base, hostHeartbeatPath, "", strings.Replace(otherHB, `"sequence":1`, `"sequence":2`, 1), http.StatusUnauthorized, "HOST_UNAUTHENTICATED", nil)
		requireReusedConnection = false
		replacement := l.client(t, authority.issue(t, other.Subject, 6))
		var recovered heartbeat
		post(replacement, l.base, hostHeartbeatPath, "", otherHB, http.StatusOK, "", &recovered)
		if recovered.Disposition != hostidentity.Replay || !recovered.RecordedAt.Equal(otherAccepted.RecordedAt) {
			t.Fatal("managed recovery changed durable receipt")
		}
		l.close(t)
		var sessions, receipts int
		if err := admin.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM public.compute_host_sessions WHERE host_id=$1),
			(SELECT count(*) FROM public.compute_host_session_heartbeats WHERE host_id=$1)`, other.HostID).
			Scan(&sessions, &receipts); err != nil || sessions != 1 || receipts != 1 {
			t.Fatalf("managed listener changed durable rows: %d/%d err=%v", sessions, receipts, err)
		}
		if runtime.Ready() || runtime.Running() || runtime.Refresh(ctx) == nil {
			t.Fatal("closed listener reopened runtime")
		}
		t.Log("host_session_managed_dual=PASS tls=1.3 clusters=2 writer=restricted refresh=automatic stale=503 recovered=true revoked=401 connection=reused rows=unchanged shutdown=closed production=false")
		if network {
			t.Log("host_session_network_dual=PASS tls=1.3 clusters=2 anchor=https signer=committed reader=restricted writer=restricted unavailable=503 recovered=true stale=503 revoked=401 connection=reused rows=unchanged shutdown=closed production=false")
		}
		return
	}
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	runtimeHandler, err := NewHostSessionIngressHandler(HostSessionIngressDependencies{
		HostTrustRoots: authority.roots, HostTrustDomain: "ccp.example",
		HostRevocationRuntime: runtime, Now: time.Now, Repository: repo,
	})
	if err != nil {
		t.Fatal(err)
	}
	runtimeServer, runtimeClient := startHostSessionIngressTLSServer(t, runtimeHandler, authority.roots, &otherCert)
	var runtimeReplay session
	post(runtimeClient, runtimeServer.URL, hostSessionStartPath, startKey+"-other", startBody, http.StatusCreated, "", &runtimeReplay)
	if runtimeReplay.SessionID != otherSession.SessionID {
		t.Fatal("runtime mode did not preserve durable start replay")
	}
	otherHB := fmt.Sprintf("{\"epoch\":1,\"session_id\":%q,\"sequence\":1,\"agent_version\":\"fixture-v1\"}", otherSession.SessionID)
	var runtimeHeartbeat heartbeat
	post(runtimeClient, runtimeServer.URL, hostHeartbeatPath, "", otherHB, http.StatusOK, "", &runtimeHeartbeat)
	if runtimeHeartbeat.Disposition != hostidentity.Replay || !runtimeHeartbeat.RecordedAt.Equal(otherAccepted.RecordedAt) {
		t.Fatal("runtime mode changed durable heartbeat replay")
	}
	if dual {
		now := time.Now()
		raw := authority.revocationList(t, now.Add(-time.Minute), now.Add(time.Hour), 3)
		dualFixture.publish(t, ctx, raw)
		requireReusedConnection = true
		post(runtimeClient, runtimeServer.URL, hostSessionStartPath, startKey+"-other", startBody, http.StatusUnauthorized, "HOST_UNAUTHENTICATED", nil)
		post(runtimeClient, runtimeServer.URL, hostHeartbeatPath, "", strings.Replace(otherHB, `"sequence":1`, `"sequence":2`, 1), http.StatusUnauthorized, "HOST_UNAUTHENTICATED", nil)
		requireReusedConnection = false
		dualFixture.recover(t, ctx)
	} else {
		advanceIngressRevocationRuntime(t, authority, runtime, runtimeReader, 3)
	}
	requireReusedConnection = true
	post(runtimeClient, runtimeServer.URL, hostSessionStartPath, startKey+"-other", startBody, http.StatusUnauthorized, "HOST_UNAUTHENTICATED", nil)
	post(runtimeClient, runtimeServer.URL, hostHeartbeatPath, "", strings.Replace(otherHB, `"sequence":1`, `"sequence":2`, 1), http.StatusUnauthorized, "HOST_UNAUTHENTICATED", nil)
	requireReusedConnection = false
	var runtimeSessions, runtimeReceipts int
	if err := admin.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM public.compute_host_sessions WHERE host_id=$1),
		(SELECT count(*) FROM public.compute_host_session_heartbeats WHERE host_id=$1)`, other.HostID).
		Scan(&runtimeSessions, &runtimeReceipts); err != nil || runtimeSessions != 1 || runtimeReceipts != 1 {
		t.Fatalf("revoked runtime request changed rows: %d/%d err=%v", runtimeSessions, runtimeReceipts, err)
	}
	if dual {
		// A separately issued, unrevoked credential for the same authorized
		// host must recover access without rewriting its original receipt.
		replacement := authority.issue(t, other.Subject, 6)
		replacementServer, replacementClient := startHostSessionIngressTLSServer(t, runtimeHandler, authority.roots, &replacement)
		var recovered heartbeat
		post(replacementClient, replacementServer.URL, hostHeartbeatPath, "", otherHB, http.StatusOK, "", &recovered)
		if recovered.Disposition != hostidentity.Replay || !recovered.RecordedAt.Equal(otherAccepted.RecordedAt) {
			t.Fatal("recovery changed durable receipt")
		}
		t.Log("host_session_dual_crl=PASS tls=1.3 clusters=2 signer=committed reader=restricted writer=restricted stale=denied recovery=verified revoked=denied connection=reused rows=unchanged replay=stable production=false")
	} else {
		t.Log("host_session_runtime_fence=PASS tls=1.3 connection=reused postgres=real writer=restricted replay=stable revoked=denied rows=unchanged anchor=fixture production=false")
	}
	t.Log("host_session_ingress=PASS tls=1.3 postgres=real writer=restricted identity=bound restart=replayed foreign=denied revoked=denied audit=verified physical_gpu=false")
}
