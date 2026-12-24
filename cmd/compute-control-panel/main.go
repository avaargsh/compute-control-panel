package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
	"github.com/avaargsh/compute-control-panel/internal/httpapi"
)

// run owns service admission and shutdown. Domain API writes will only be
// admitted once a durable store and authorization boundary are integrated.
func run(ctx context.Context, addr string, logger *slog.Logger) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	var ready atomic.Bool
	srv := &http.Server{
		Handler:           httpapi.Handler(&ready),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 16,
	}
	stopped := make(chan error, 1)
	ready.Store(true)
	logger.Info("control plane listening", "addr", ln.Addr().String())
	go func() { stopped <- srv.Serve(ln) }()
	select {
	case err := <-stopped:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		ready.Store(false)
		drain, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := srv.Shutdown(drain); err != nil {
			_ = srv.Close()
			return err
		}
		return nil
	}
}

func logGPUObservationFailure(message string, err error) {
	code, hint := gpuobservation.PublicFailure(err)
	slog.Error(message, "reason_code", code, "hint", hint)
}

func main() {
	args := os.Args[1:]
	if len(args) == 1 && buildinfo.VersionRequested(args) {
		fmt.Println(buildinfo.Line("compute-control-panel"))
		return
	}
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Println("Usage: compute-control-panel [--version | --serve-native-batch | --render-native-batch-admission | --native-batch-class-digest | --check-pool-database | --observe-nvidia | --observe-node-nvidia | --observe-node-gpu | --observe-metax | --observe-node-metax]")
		fmt.Println("With no arguments, start the metadata/health listener.\n--serve-native-batch explicitly starts the loopback development mTLS API and native worker.\n--render-native-batch-admission emits required Kubernetes admission manifests; --native-batch-class-digest prints the immutable class digest.\nAll three use CCP_NATIVE_BATCH_CONFIG_FILE; credentials remain in separate files.")
		fmt.Println("--check-pool-database validates candidate Pool database credentials and exits without listening.")
		fmt.Println("Configure CCP_POOL_IDENTITY_DSN_FILE, CCP_POOL_READER_DSN_FILE, CCP_POOL_IDENTITY_LOGIN,")
		fmt.Println("CCP_POOL_READER_LOGIN, CCP_POOL_DATABASE and CCP_POOL_HOST_ROUTES (required or not-required).")
		fmt.Println("--observe-nvidia compares local NVML and nvidia-smi observations without listening.")
		fmt.Println("Append --html to an NVIDIA observation command for a private, offline report (JSON remains the default).")
		fmt.Println("Configure CCP_NVML_PROBE, CCP_NVIDIA_SMI and independently recorded CCP_EXPECTED_GPU_UUIDS.")
		fmt.Println("--observe-node-nvidia adds a pinned Kubernetes Node API check; never starts a listener.")
		fmt.Println("Append --capabilities to --observe-node-nvidia for a separate unsigned device capability JSON report.")
		fmt.Println("Also configure CCP_GPU_API_SERVER, CCP_GPU_API_CA_FILE, CCP_GPU_API_TOKEN_FILE, CCP_GPU_NODE_NAME and CCP_GPU_NODE_UID.")
		fmt.Println("--observe-node-gpu adds namespace-scoped kubelet references in the same Node identity bracket (Linux only).")
		fmt.Println("Also configure CCP_GPU_NAMESPACE and CCP_GPU_PODRESOURCES_SOCKET.")
		fmt.Println("--observe-metax emits a local unsigned JSON capability report; configure CCP_METAX_SMI (absolute path).")
		fmt.Println("--observe-node-metax adds pinned Node checks using the same API configuration.")
		fmt.Println("Append --status to --observe-node-metax for bracketed memory, driver and MACA observations.")
		fmt.Println("Configure CCP_METAX_EXPECTED_BINDINGS: independent BDF,function,UUID tuples separated by whitespace; use - for absent PF UUID.")
		return
	}
	observeMetaX := len(args) == 1 && args[0] == "--observe-metax"
	metaXStatus := len(args) == 2 && args[0] == "--observe-node-metax" && args[1] == "--status"
	observeNodeMetaX := (len(args) == 1 && args[0] == "--observe-node-metax") || metaXStatus
	checkPool := len(args) == 1 && args[0] == "--check-pool-database"
	nativeBatch := len(args) == 1 && (args[0] == "--serve-native-batch" || args[0] == "--render-native-batch-admission" || args[0] == "--native-batch-class-digest")
	htmlReport := len(args) == 2 && args[1] == "--html"
	capabilityReport := len(args) == 2 && args[0] == "--observe-node-nvidia" && args[1] == "--capabilities"
	observeNVIDIA := (len(args) == 1 || htmlReport) && args[0] == "--observe-nvidia"
	observeNodeNVIDIA := (len(args) == 1 || htmlReport) && args[0] == "--observe-node-nvidia"
	observeNodeGPU := (len(args) == 1 || htmlReport) && args[0] == "--observe-node-gpu"
	if len(args) != 0 && !nativeBatch && !checkPool && !observeNVIDIA && !observeNodeNVIDIA && !observeNodeGPU && !capabilityReport && !observeMetaX && !observeNodeMetaX {
		slog.Error("unsupported arguments; use --help")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if nativeBatch {
		path := os.Getenv("CCP_NATIVE_BATCH_CONFIG_FILE")
		var err error
		switch args[0] {
		case "--serve-native-batch":
			err = runNativeBatch(ctx, path, slog.Default())
		case "--render-native-batch-admission":
			err = renderNativeBatchAdmission(path, os.Stdout)
		case "--native-batch-class-digest":
			err = nativeBatchClassDigest(path, os.Stdout)
		}
		if err != nil {
			slog.Error("native batch command failed", "reason", nativeBatchFailureCode(err))
			os.Exit(1)
		}
		return
	}
	if observeNodeMetaX {
		if err := runNodeMetaXCapabilityObservation(ctx, os.Stdout, metaXStatus); err != nil {
			logGPUObservationFailure("Node MetaX capability observation failed", err)
			os.Exit(1)
		}
		return
	}
	if observeMetaX {
		if err := runMetaXCapabilityObservation(ctx, os.Stdout, os.Getenv("CCP_METAX_SMI"), buildinfo.Line("compute-control-panel")); err != nil {
			logGPUObservationFailure("MetaX capability observation failed", err)
			os.Exit(1)
		}
		return
	}
	if capabilityReport {
		if err := runNodeNVIDIACapabilityObservation(ctx, os.Stdout); err != nil {
			logGPUObservationFailure("Node NVIDIA capability observation failed", err)
			os.Exit(1)
		}
		return
	}
	if observeNodeGPU {
		if err := runScopedNodeGPUObservation(ctx, os.Stdout, htmlReport); err != nil {
			logGPUObservationFailure("Scoped Node GPU observation failed", err)
			os.Exit(1)
		}
		return
	}
	if observeNodeNVIDIA {
		if err := runNodeNVIDIAObservation(ctx, os.Stdout, htmlReport); err != nil {
			logGPUObservationFailure("Node NVIDIA observation failed", err)
			os.Exit(1)
		}
		return
	}
	if observeNVIDIA {
		if err := runNVIDIAObservation(ctx, os.Stdout, htmlReport); err != nil {
			logGPUObservationFailure("NVIDIA observation failed", err)
			os.Exit(1)
		}
		return
	}
	if checkPool {
		cfg := poolDBConfigFromEnv()
		if err := runPoolDBCheck(ctx, cfg); err != nil {
			slog.Error(err.Error())
			os.Exit(1)
		}
		fmt.Printf("pool_database_preflight=PASS mode=read-only host_routes=%s listener=false\n", cfg.hostRoutes)
		return
	}
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	if err := run(ctx, addr, slog.Default()); err != nil {
		slog.Error("control plane stopped", "error", err)
		os.Exit(1)
	}
}
