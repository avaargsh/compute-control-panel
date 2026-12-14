// ccp-console is an opt-in local HTTPS API for a single administrator.
// It does not mount routes in the default CCP service or serve a Demo fallback.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/asn1"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
	"github.com/avaargsh/compute-control-panel/internal/consoleauth"
	"github.com/avaargsh/compute-control-panel/internal/consoleui"
	"github.com/avaargsh/compute-control-panel/internal/httpapi"
	"github.com/avaargsh/compute-control-panel/internal/kubeinventory"
	"github.com/avaargsh/compute-control-panel/internal/observation"
)

type liveConfig struct {
	Auth               consoleauth.Config
	Inventory          kubeinventory.Config
	Reference          referenceConfig
	HostInventory      hostInventoryConfig
	UIEnabled          bool
	ReactUIEnabled     bool
	browserCertificate tls.Certificate
}

func validateReactSelection(legacy, react bool) error {
	if react && legacy {
		return errors.New("console -ui-react is mutually exclusive with -ui-enable")
	}
	return nil
}

func newLiveHandler(cfg liveConfig) (http.Handler, error) {
	if err := validateReactSelection(cfg.UIEnabled, cfg.ReactUIEnabled); err != nil {
		return nil, err
	}
	if err := cfg.HostInventory.validate(cfg.UIEnabled, cfg.ReactUIEnabled); err != nil {
		return nil, err
	}
	if cfg.Auth.TenantID != cfg.Inventory.TenantID || cfg.Auth.ProjectID != cfg.Inventory.ProjectID {
		return nil, errors.New("console session and inventory scope must match")
	}
	if err := cfg.Reference.validate(cfg.Inventory.TokenFile, cfg.Inventory.ResourceNames); err != nil {
		return nil, err
	}
	cfg.Inventory.Now = cfg.Auth.Now
	reader, err := kubeinventory.NewReader(cfg.Inventory)
	if err != nil {
		return nil, err
	}
	var references httpapi.GPUReferenceReader
	if cfg.Reference.Enabled {
		references, err = newReferenceReader(cfg.Inventory, cfg.Reference)
		if err != nil {
			return nil, err
		}
	}
	var api http.Handler
	if cfg.HostInventory.Enabled {
		api, err = newHostInventoryAPI(cfg, reader, references)
	} else if cfg.Reference.Enabled {
		api, err = consoleauth.NewHandlerWithGPUReferences(cfg.Auth, reader, references, cfg.Reference.Resource)
	} else {
		api, err = consoleauth.NewHandler(cfg.Auth, reader)
	}
	if err != nil {
		return nil, err
	}
	host := strings.TrimPrefix(cfg.Auth.Origin, "https://")
	if cfg.ReactUIEnabled {
		assets, err := consoleui.ReactAssets()
		if err != nil {
			return nil, err
		}
		if cfg.HostInventory.Enabled {
			return consoleui.ReactHandlerWithHostInventory(host, "live", assets, api, cfg.Reference.Enabled)
		}
		if cfg.Reference.Enabled {
			return consoleui.ReactHandlerWithGPUReferences(host, "live", assets, api)
		}
		return consoleui.ReactHandler(host, "live", assets, api)
	}
	if cfg.UIEnabled {
		return consoleui.LiveHandler(host, api)
	}
	return api, nil
}

const consoleHost = "127.0.0.1"

var oidKeyUsage = asn1.ObjectIdentifier{2, 5, 29, 15}

func validateListen(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != consoleHost {
		return errors.New("console must bind explicitly to 127.0.0.1")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return errors.New("console requires an explicit valid port")
	}
	return nil
}

// This checks the presented leaf, not browser trust or the full issuing chain.
func loadConsoleCertificate(certFile, keyFile string, now time.Time) (tls.Certificate, error) {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return tls.Certificate{}, errors.New("console TLS credentials unavailable")
	}
	leaf := cert.Leaf
	if leaf == nil {
		leaf, err = x509.ParseCertificate(cert.Certificate[0])
		if err != nil {
			return tls.Certificate{}, errors.New("console TLS certificate is invalid")
		}
	}
	if leaf.VerifyHostname(consoleHost) != nil {
		return tls.Certificate{}, errors.New("console TLS certificate is not valid for " + consoleHost + "; include this IP in the subject alternative names")
	}
	if now.Before(leaf.NotBefore) || now.After(leaf.NotAfter) {
		return tls.Certificate{}, errors.New("console TLS certificate is outside its validity period")
	}
	// TLS 1.3 uses a certificate to sign the handshake (RFC 8446 §4.4.2.2).
	for _, ext := range leaf.Extensions {
		if ext.Id.Equal(oidKeyUsage) && leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0 {
			return tls.Certificate{}, errors.New("console TLS certificate is not valid for digital signatures")
		}
	}
	if len(leaf.ExtKeyUsage)+len(leaf.UnknownExtKeyUsage) != 0 {
		for _, usage := range leaf.ExtKeyUsage {
			if usage == x509.ExtKeyUsageServerAuth || usage == x509.ExtKeyUsageAny {
				return cert, nil
			}
		}
		return tls.Certificate{}, errors.New("console TLS certificate is not valid for server authentication")
	}
	return cert, nil
}

// prepareConsole validates the same inputs for startup and offline preflight.
// It constructs the handlers without binding a listener or calling Kubernetes.
func prepareConsole(addr, certFile, keyFile string, cfg liveConfig) (tls.Certificate, http.Handler, error) {
	if err := validateListen(addr); err != nil {
		return tls.Certificate{}, nil, err
	}
	if certFile == "" || keyFile == "" || cfg.Auth.Origin != "https://"+addr {
		return tls.Certificate{}, nil, errors.New("console requires explicit TLS certificate, key and matching HTTPS origin")
	}
	cert, err := loadConsoleCertificate(certFile, keyFile, time.Now())
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	cfg.browserCertificate = cert
	h, err := newLiveHandler(cfg)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	return cert, h, nil
}

// checkNodeSource exercises the exact configured Node reader without binding
// the Console or releasing any inventory identities. It does not verify the
// browser session, optional GPU-reference source, or physical device state.
func checkNodeSource(ctx context.Context, cfg liveConfig) (nodes, gpuReports int, err error) {
	if cfg.Auth.Now == nil || cfg.Auth.TenantID != cfg.Inventory.TenantID || cfg.Auth.ProjectID != cfg.Inventory.ProjectID {
		return 0, 0, observation.ErrSourceInvalid
	}
	cfg.Inventory.Now = cfg.Auth.Now
	reader, err := kubeinventory.NewReader(cfg.Inventory)
	if err != nil {
		return 0, 0, err
	}
	snapshot, err := reader.ListObservations(ctx, cfg.Auth.TenantID, []string{cfg.Auth.ProjectID})
	if err != nil {
		return 0, 0, err
	}
	if snapshot.DataMode != observation.ModeLive {
		return 0, 0, observation.ErrSourceInvalid
	}
	now := cfg.Auth.Now().UTC()
	for _, record := range snapshot.Items {
		if record.TenantID != cfg.Auth.TenantID || record.ProjectID != cfg.Auth.ProjectID {
			return 0, 0, observation.ErrSourceInvalid
		}
		if _, err := observation.Project(record, now); err != nil {
			return 0, 0, observation.ErrSourceInvalid
		}
		switch record.Resource.Kind {
		case "Node":
			nodes++
		case "NodeGPUResource":
			gpuReports++
		default:
			return 0, 0, observation.ErrSourceInvalid
		}
	}
	return nodes, gpuReports, nil
}

func run(ctx context.Context, addr, certFile, keyFile string, cfg liveConfig, logger *slog.Logger) error {
	cert, h, err := prepareConsole(addr, certFile, keyFile, cfg)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	return serveConsole(ctx, ln, cert, h, logger)
}

// serveConsole is shared by the opt-in command and real TLS acceptance tests.
func serveConsole(ctx context.Context, ln net.Listener, cert tls.Certificate, h http.Handler, logger *slog.Logger) error {
	srv := &http.Server{
		Handler:           h,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}},
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    1 << 16,
	}
	done := make(chan error, 1)
	logger.Info("console HTTPS listener bound", "url", "https://"+ln.Addr().String())
	go func() { done <- srv.ServeTLS(ln, "", "") }()
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			_ = srv.Close()
			return err
		}
		return nil
	}
}

const maxAdminVerifierSize = 256

func readAdminVerifier(path string) ([]byte, error) {
	unavailable := errors.New("console bcrypt verifier unavailable")
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxAdminVerifierSize {
		return nil, unavailable
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, unavailable
	}
	defer f.Close()
	// Guard the amount read even if a regular file grows after inspection.
	hash, err := io.ReadAll(io.LimitReader(f, maxAdminVerifierSize+1))
	if err != nil || len(hash) > maxAdminVerifierSize {
		return nil, unavailable
	}
	return []byte(strings.TrimSpace(string(hash))), nil
}

func main() {
	flag.Bool("version", false, "print build identity and exit (standalone flag)")
	addr := flag.String("addr", consoleHost+":8443", "explicit loopback HTTPS address")
	cert := flag.String("tls-cert", "", "TLS certificate file")
	key := flag.String("tls-key", "", "TLS private key file")
	user := flag.String("admin-user", "", "configured administrator username")
	hashFile := flag.String("admin-bcrypt-file", "", "file containing pre-provisioned bcrypt verifier")
	tenant := flag.String("tenant", "", "trusted tenant ID")
	project := flag.String("project", "", "trusted project ID")
	cluster := flag.String("cluster", "", "trusted cluster ID")
	api := flag.String("kube-api", "", "Kubernetes HTTPS origin")
	ca := flag.String("kube-ca", "", "Kubernetes CA file")
	token := flag.String("kube-token-file", "", "rotatable read-only ServiceAccount token file")
	resources := flag.String("gpu-resources", "", "comma-separated explicit extended resource names")
	checkConfig := flag.Bool("check-config", false, "validate local configuration without listening or contacting Kubernetes")
	checkSource := flag.Bool("check-node-source", false, "verify configured Kubernetes Node inventory read without listening")
	uiEnabled := flag.Bool("ui-enable", false, "explicitly enable local read-only Live browser UI")
	reactUI := flag.Bool("ui-react", false, "explicitly enable the embedded React Live preview")
	reference := registerReferenceFlags(flag.CommandLine)
	hostInventory := registerHostInventoryFlags(flag.CommandLine)
	flag.Parse()
	if flag.NArg() != 0 {
		slog.Error("console does not accept positional arguments")
		os.Exit(2)
	}

	versionSeen := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "version" {
			versionSeen = true
		}
	})
	if versionSeen {
		if len(os.Args) != 2 || !buildinfo.VersionRequested(os.Args[1:]) {
			slog.Error("console version requires a standalone -version or --version")
			os.Exit(2)
		}
		fmt.Println(buildinfo.Line("ccp-console"))
		return
	}

	if *checkConfig && *checkSource {
		slog.Error("console -check-config and -check-node-source are mutually exclusive")
		os.Exit(2)
	}

	if err := validateReactSelection(*uiEnabled, *reactUI); err != nil {
		slog.Error(err.Error())
		os.Exit(2)
	}

	// Secret material is read from files, never command-line passwords.
	hash, err := readAdminVerifier(*hashFile)
	if err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}
	cfg := liveConfig{
		Auth: consoleauth.Config{
			Username: *user, PasswordBcryptHash: hash,
			TenantID: *tenant, ProjectID: *project, Origin: "https://" + *addr,
			SessionTTL: time.Hour, Now: time.Now,
		},
		Reference:      *reference,
		HostInventory:  *hostInventory,
		UIEnabled:      *uiEnabled,
		ReactUIEnabled: *reactUI,
		Inventory: kubeinventory.Config{
			APIServer: *api, CAFile: *ca, TokenFile: *token, ClusterID: *cluster,
			TenantID: *tenant, ProjectID: *project, ResourceNames: strings.Split(*resources, ","),
			ObservationTTL: time.Minute, Timeout: 3 * time.Second,
		},
	}
	if *checkConfig || *checkSource {
		if _, _, err := prepareConsole(*addr, *cert, *key, cfg); err != nil {
			slog.Error("console configuration invalid", "error", err)
			os.Exit(1)
		}
		if *checkConfig {
			slog.Info("console local configuration valid (no listener or Kubernetes request)")
			return
		}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if *checkSource {
		// Bound the whole operation, not only each paginated HTTP request.
		checkCtx, stop := context.WithTimeout(ctx, 30*time.Second)
		defer stop()
		nodes, reports, err := checkNodeSource(checkCtx, cfg)
		if err != nil {
			reason := observation.SourceFailureReason(err)
			if reason == "" {
				reason = "SOURCE_INVALID"
			}
			slog.Error("console Node source read failed", "reason_code", reason)
			os.Exit(1)
		}
		slog.Info("console Node source read verified (no listener)", "nodes", nodes,
			"gpu_reports", reports, "physical_gpu_verified", false)
		return
	}
	if err := run(ctx, *addr, *cert, *key, cfg, slog.Default()); err != nil {
		slog.Error("console stopped", "error", err)
		os.Exit(1)
	}
}
