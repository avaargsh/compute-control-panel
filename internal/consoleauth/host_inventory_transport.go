package consoleauth

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"time"
)

const hostInventoryMaxBody = 4 << 20

var errHostInventoryTransport = errors.New("host inventory source unavailable")

// hostInventoryTransport is a server-only, deployment-pinned transport for
// the service-authenticated Host Inventory endpoint. Its expected binding must
// be derived from trusted deployment scope, never from a browser or response.
// It does not authorize a Console session or permit raw responses to be published.
// The caller must independently authorize the complete binding before and after
// reading and validate the evidence and its lifetime before publication.
type hostInventoryTransport struct {
	endpoint        string
	client          *http.Client
	expectedBinding string
}

func newHostInventoryTransport(origin string, roots *x509.CertPool, identity tls.Certificate, timeout time.Duration, expectedBinding string) (*hostInventoryTransport, error) {
	decoded, err := hex.DecodeString(expectedBinding)
	if err != nil || len(decoded) != 32 || hex.EncodeToString(decoded) != expectedBinding {
		return nil, errHostInventoryTransport
	}
	u, err := url.Parse(origin)
	if err != nil || u == nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || origin != "https://"+u.Host || roots == nil || len(identity.Certificate) == 0 || identity.PrivateKey == nil || timeout <= 0 || timeout > 30*time.Second {
		return nil, errHostInventoryTransport
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots.Clone(), Certificates: []tls.Certificate{identity}, MinVersion: tls.VersionTLS13}, DisableCompression: true, MaxResponseHeaderBytes: 64 << 10, IdleConnTimeout: 30 * time.Second}
	return &hostInventoryTransport{endpoint: origin + "/api/v1/host-inventory", expectedBinding: expectedBinding, client: &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// read deliberately accepts no browser request, headers, cookies, query or URL.
// A successful read returns bounded JSON bytes, NOT verified evidence.
func (t *hostInventoryTransport) read(ctx context.Context) (json.RawMessage, error) {
	if t == nil || t.client == nil || t.expectedBinding == "" || ctx == nil || ctx.Err() != nil {
		return nil, errHostInventoryTransport
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.endpoint, nil)
	if err != nil {
		return nil, errHostInventoryTransport
	}
	req.Header.Set("Accept", "application/json")
	res, err := t.client.Do(req)
	if err != nil {
		return nil, errHostInventoryTransport
	}
	defer res.Body.Close()
	media, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || res.StatusCode != http.StatusOK || res.ContentLength > hostInventoryMaxBody {
		return nil, errHostInventoryTransport
	}
	bindings := res.Header.Values("X-CCP-Host-Inventory-Binding")
	if len(bindings) != 1 || bindings[0] != t.expectedBinding {
		return nil, errHostInventoryTransport
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, hostInventoryMaxBody+1))
	if err != nil || len(body) > hostInventoryMaxBody || !json.Valid(body) || ctx.Err() != nil {
		return nil, errHostInventoryTransport
	}
	return json.RawMessage(body), nil
}
