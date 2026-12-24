package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

const hostRevocationAnchorPath = "/internal/v1/host-revocation/anchor"
const hostAnchorProofSize = 8 + 32 + 64

var hostAnchorHTTPScope = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$")

// NewHostRevocationAnchorHandler is an unmounted, single-scope signing
// handler. The caller must provide a separate TLS listener requiring
// verified client certificates. A pinned client leaf further restricts
// access to the explicitly provisioned runtime service identity.
// The nonce is the only request input; the caller cannot choose a revision.
func NewHostRevocationAnchorHandler(signer *hostidentity.HostRevocationAnchorSigner, scope string, clientLeaf [32]byte, timeout time.Duration) (http.Handler, error) {
	if signer == nil || !hostAnchorHTTPScope.MatchString(scope) || clientLeaf == ([32]byte{}) ||
		timeout <= 0 || timeout > 10*time.Second {
		return nil, errors.New("invalid independent anchor handler configuration")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+hostRevocationAnchorPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !verifiedHostClientTLS(r) || sha256.Sum256(r.TLS.PeerCertificates[0].Raw) != clientLeaf {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.RawQuery != "" || r.Header.Get("Content-Encoding") != "" ||
			r.Header.Get("Content-Type") != "application/octet-stream" || len(r.Header.Values("Content-Type")) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer r.Body.Close()
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32))
		if err != nil || len(raw) != 32 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var nonce [32]byte
		copy(nonce[:], raw)
		if nonce == ([32]byte{}) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		proof, err := signer.ReadAnchor(ctx, scope, nonce)
		if err != nil || ctx.Err() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		out := make([]byte, hostAnchorProofSize)
		binary.BigEndian.PutUint64(out[:8], uint64(proof.Anchor.Revision))
		copy(out[8:40], proof.Anchor.Digest[:])
		copy(out[40:], proof.Signature[:])
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(out)
	})
	return mux, nil
}

// HostRevocationAnchorHTTPS implements the read-only transport. The Runtime
// verifies the signed proof against its independently pinned Ed25519 key.
// No private signing key, database publisher or arbitrary request URL is
// accepted here.
type HostRevocationAnchorHTTPS struct {
	endpoint string
	scope    string
	client   *http.Client
}

var _ hostidentity.HostRevocationSignedAnchorSource = (*HostRevocationAnchorHTTPS)(nil)

func NewHostRevocationAnchorHTTPS(origin, scope string, roots *x509.CertPool, clientCert tls.Certificate, timeout time.Duration) (*HostRevocationAnchorHTTPS, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		!hostAnchorHTTPScope.MatchString(scope) || roots == nil || len(clientCert.Certificate) == 0 ||
		clientCert.PrivateKey == nil || timeout <= 0 || timeout > 10*time.Second {
		return nil, errors.New("invalid independent anchor HTTPS configuration")
	}
	u.Path = hostRevocationAnchorPath
	// A dedicated transport deliberately ignores environment proxies.
	// Redirects are never followed; the configured authority is fixed.
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion:   tls.VersionTLS13,
			RootCAs:      roots.Clone(),
			Certificates: []tls.Certificate{clientCert},
		},
		DialContext:            (&net.Dialer{Timeout: timeout}).DialContext,
		TLSHandshakeTimeout:    timeout,
		ResponseHeaderTimeout:  timeout,
		IdleConnTimeout:        30 * time.Second,
		MaxResponseHeaderBytes: 16 * 1024,
		MaxIdleConns:           2,
		MaxIdleConnsPerHost:    2,
		MaxConnsPerHost:        4,
		DisableCompression:     true,
	}
	return &HostRevocationAnchorHTTPS{
		endpoint: u.String(),
		scope:    scope,
		client: &http.Client{
			Transport: tr,
			Timeout:   timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func (s *HostRevocationAnchorHTTPS) CloseIdleConnections() {
	if s != nil && s.client != nil {
		s.client.CloseIdleConnections()
	}
}

func (s *HostRevocationAnchorHTTPS) ReadAnchor(ctx context.Context, scope string, nonce [32]byte) (hostidentity.HostRevocationAnchorProof, error) {
	var zero hostidentity.HostRevocationAnchorProof
	denied := hostidentity.ErrHostRevocationCheckpointAuthority
	if s == nil || s.client == nil || ctx == nil || ctx.Err() != nil || scope != s.scope || nonce == ([32]byte{}) {
		return zero, denied
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(nonce[:]))
	if err != nil {
		return zero, denied
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := s.client.Do(req)
	if err != nil {
		return zero, denied
	}
	defer resp.Body.Close()
	media, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || resp.TLS == nil || resp.TLS.Version < tls.VersionTLS13 ||
		len(resp.TLS.VerifiedChains) == 0 || err != nil || media != "application/octet-stream" || len(params) != 0 ||
		len(resp.Header.Values("Content-Type")) != 1 || resp.Header.Get("Content-Encoding") != "" ||
		resp.Header.Get("Cache-Control") != "no-store" {
		return zero, denied
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, hostAnchorProofSize+1))
	if err != nil || len(raw) != hostAnchorProofSize || ctx.Err() != nil {
		return zero, denied
	}
	proof := hostidentity.HostRevocationAnchorProof{}
	proof.Anchor.Revision = int64(binary.BigEndian.Uint64(raw[:8]))
	copy(proof.Anchor.Digest[:], raw[8:40])
	copy(proof.Signature[:], raw[40:])
	if proof.Anchor.Revision <= 0 || proof.Anchor.Digest == ([32]byte{}) || proof.Signature == ([64]byte{}) {
		return zero, denied
	}
	return proof, nil
}
