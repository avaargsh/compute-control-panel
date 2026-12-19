package provider_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
	"golang.org/x/crypto/bcrypt"
)

// Exercise the actual command, not a test-only Handler. Only the disposable
// Kind DRA fixture may run this test; the driver and GPU quantity are simulated.
func TestKindInstalledConsoleGPUReferences(t *testing.T) {
	react := os.Getenv("CCP_IDENTITY_REACT") == "1"
	if os.Getenv("CCP_TEST_DISPOSABLE_IDENTITY") != "1" {
		t.Skip("requires disposable Kind")
	}
	for _, name := range []string{"CCP_IDENTITY_CONSOLE", "CCP_IDENTITY_INVENTORY_TOKEN", "CCP_IDENTITY_TOKEN", "CCP_IDENTITY_API", "CCP_IDENTITY_CA", "CCP_IDENTITY_NODE", "CCP_IDENTITY_NODE_UID", "CCP_IDENTITY_NAMESPACE", "CCP_IDENTITY_CLAIM"} {
		if os.Getenv(name) == "" {
			t.Fatalf("missing fixture variable %s", name)
		}
	}
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	privateDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	certPath := write("console.pem", certPEM)
	keyPath := write("console.key", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateDER}))
	const password = "disposable-installed-console-password"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	hashPath := write("admin.bcrypt", hash)
	token, err := os.ReadFile(os.Getenv("CCP_IDENTITY_TOKEN"))
	if err != nil {
		t.Fatal(err)
	}
	referenceToken := write("reference.token", token)
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		t.Fatal("fixture TLS CA invalid")
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs: roots, MinVersion: tls.VersionTLS13,
	}}, Timeout: 15 * time.Second}
	defer client.CloseIdleConnections()
	const resource = "ccp-smoke.example/gpu"
	const path = "/api/v1/gpu-references"
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	start := func(enabled bool) (string, func()) {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		if err := ln.Close(); err != nil {
			t.Fatal(err)
		}
		args := []string{
			"-addr", addr, "-tls-cert", certPath, "-tls-key", keyPath,
			"-admin-user", "kind-admin", "-admin-bcrypt-file", hashPath,
			"-tenant", "kind-tenant", "-project", "kind-project", "-cluster", "disposable-kind",
			"-kube-api", os.Getenv("CCP_IDENTITY_API"), "-kube-ca", os.Getenv("CCP_IDENTITY_CA"),
			"-kube-token-file", os.Getenv("CCP_IDENTITY_INVENTORY_TOKEN"), "-gpu-resources", resource,
		}
		if react {
			args = append(args, "-ui-react")
		}
		if enabled {
			args = append(args, "-gpu-reference-enable",
				"-gpu-reference-node", os.Getenv("CCP_IDENTITY_NODE"),
				"-gpu-reference-node-uid", os.Getenv("CCP_IDENTITY_NODE_UID"),
				"-gpu-reference-namespace", os.Getenv("CCP_IDENTITY_NAMESPACE"),
				"-gpu-reference-resource", resource, "-gpu-reference-token-file", referenceToken,
				"-gpu-reference-socket", "/var/lib/kubelet/pod-resources/kubelet.sock")
		}
		binary := os.Getenv("CCP_IDENTITY_CONSOLE")
		preflight := exec.CommandContext(ctx, binary, append(append([]string(nil), args...), "-check-config")...)
		if err := preflight.Run(); err != nil {
			t.Fatalf("installed console preflight failed: %v", err)
		}
		cmd := exec.CommandContext(ctx, binary, args...)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		stopped := false
		stop := func() {
			if !stopped {
				stopped = true
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		}
		t.Cleanup(stop)
		origin := "https://" + addr
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			resp, err := client.Get(origin + path)
			if err == nil {
				_ = resp.Body.Close()
				want := http.StatusNotFound
				if enabled {
					want = http.StatusUnauthorized
				}
				if resp.StatusCode != want {
					t.Fatalf("anonymous enabled=%v status=%d", enabled, resp.StatusCode)
				}
				return origin, stop
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatal("installed console did not become reachable")
		return "", stop
	}
	_, stopDefault := start(false)
	stopDefault()
	origin, stopEnabled := start(true)
	defer stopEnabled()
	request := func(method, endpoint, body string, cookie *http.Cookie, csrf string) (int, []byte, []*http.Cookie) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, origin+endpoint, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", origin)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if csrf != "" {
			req.Header.Set("X-CCP-CSRF", csrf)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, data, resp.Cookies()
	}
	if react {
		code, body, _ := request("GET", "/", "", nil, "")
		if code != 200 || !strings.Contains(string(body), `<body data-mode="live">`) {
			t.Fatalf("tagged React Live entry code=%d", code)
		}
	}
	code, _, cookies := request("POST", "/api/v1/console/login", `{"username":"kind-admin","password":"`+password+`"}`, nil, "")
	if code != 200 || len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly {
		t.Fatalf("installed console login code=%d", code)
	}
	cookie := cookies[0]
	if code, _, _ := request("GET", "/api/v1/observations", "", cookie, ""); code != 200 {
		t.Fatalf("separate inventory read code=%d", code)
	}
	if code, _, _ := request("GET", path+"?project=other", "", cookie, ""); code != 400 {
		t.Fatalf("scope injection code=%d", code)
	}
	if code, _, _ := request("POST", path, "", cookie, ""); code != 405 {
		t.Fatalf("mutation code=%d", code)
	}
	code, body, _ := request("GET", path, "", cookie, "")
	var view struct {
		State  gpuobservation.ReferenceState `json:"state"`
		Counts *struct {
			Plugin int `json:"same_resource_plugin_references"`
			Claims int `json:"namespace_claim_references"`
		} `json:"counts"`
	}
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.DisallowUnknownFields()
	if code != 200 || decoder.Decode(&view) != nil || view.State != gpuobservation.ReferencesMatched ||
		view.Counts == nil || view.Counts.Plugin != 0 || view.Counts.Claims < 1 {
		t.Fatalf("installed scoped read code=%d state=%s", code, view.State)
	}
	// Rotate to an invalid credential; the source must fail closed without counts.
	if err := os.WriteFile(referenceToken, []byte("invalid-disposable-token"), 0600); err != nil {
		t.Fatal(err)
	}
	code, body, _ = request("GET", path, "", cookie, "")
	if code != 502 || strings.Contains(string(body), "\"counts\"") {
		t.Fatalf("invalid reference credential code=%d", code)
	}
	if code, _, _ := request("GET", "/api/v1/observations", "", cookie, ""); code != 200 {
		t.Fatalf("reference failure affected inventory code=%d", code)
	}
	code, body, _ = request("GET", "/api/v1/console/session", "", cookie, "")
	var session struct {
		CSRF string `json:"csrf_token"`
	}
	if code != 200 || json.Unmarshal(body, &session) != nil || session.CSRF == "" {
		t.Fatal("session status failed")
	}
	if code, _, _ := request("POST", "/api/v1/console/logout", "", cookie, session.CSRF); code != 204 {
		t.Fatalf("logout code=%d", code)
	}
	if code, _, _ := request("GET", path, "", cookie, ""); code != 401 {
		t.Fatalf("revoked cookie code=%d", code)
	}
	if react {
		t.Log("installed_react_console_gpu_references=PASS podresources=real-kubelet dra=simulated no_capacity_authority=true")
	} else {
		t.Log("installed_console_gpu_references=PASS podresources=real-kubelet dra=simulated no_capacity_authority=true")
	}
}
