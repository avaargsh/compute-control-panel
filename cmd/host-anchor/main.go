package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
	"github.com/avaargsh/compute-control-panel/internal/httpapi"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

type config struct {
	databaseURL   string
	credentialDir string
	scope         string
	listenAddr    string
	healthAddr    string
}

var anchorScopePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

func loadConfig(lookup func(string) string) (config, error) {
	if lookup == nil {
		return config{}, errors.New("authority environment lookup is required")
	}
	cfg := config{
		databaseURL:   lookup("CCP_HOST_ANCHOR_DATABASE_URL"),
		credentialDir: lookup("CCP_HOST_ANCHOR_CREDENTIAL_DIR"),
		scope:         lookup("CCP_HOST_ANCHOR_SCOPE"),
		listenAddr:    lookup("CCP_HOST_ANCHOR_LISTEN_ADDR"),
		healthAddr:    lookup("CCP_HOST_ANCHOR_HEALTH_ADDR"),
	}
	if cfg.databaseURL == "" || cfg.credentialDir == "" || cfg.scope == "" ||
		cfg.listenAddr == "" || cfg.healthAddr == "" {
		return config{}, errors.New("all CCP_HOST_ANCHOR_* settings are required")
	}
	u, err := url.Parse(cfg.databaseURL)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") ||
		u.Hostname() == "" || u.Port() == "" || u.User == nil || u.User.Username() == "" ||
		filepath.Clean(u.Path) == "." || filepath.Clean(u.Path) == "/" || u.Fragment != "" {
		return config{}, errors.New("authority database URL must be an explicit PostgreSQL URL with a login and database")
	}
	if u.User.Username() != "ccp_host_crl_publisher" {
		return config{}, errors.New("authority database URL requires the dedicated CRL publisher login")
	}
	query := u.Query()
	rootCA := query.Get("sslrootcert")
	if query.Get("sslmode") != "verify-full" || !filepath.IsAbs(rootCA) || filepath.Clean(rootCA) != rootCA {
		return config{}, errors.New("authority database URL requires sslmode=verify-full and an absolute CA file")
	}
	if !filepath.IsAbs(cfg.credentialDir) || filepath.Clean(cfg.credentialDir) != cfg.credentialDir || cfg.credentialDir == "/" {
		return config{}, errors.New("authority credential directory must be an absolute non-root path")
	}
	if !anchorScopePattern.MatchString(cfg.scope) {
		return config{}, errors.New("invalid authority scope")
	}
	listenPort, err := validateTCPAddress(cfg.listenAddr, false)
	if err != nil {
		return config{}, errors.New("authority listen address must use an explicit IP and valid TCP port")
	}
	healthPort, err := validateTCPAddress(cfg.healthAddr, true)
	if err != nil || listenPort == healthPort {
		return config{}, errors.New("authority health address must use a separate loopback TCP port")
	}
	return cfg, nil
}

func validateTCPAddress(addr string, loopback bool) (string, error) {
	host, portText, err := net.SplitHostPort(addr)
	if err != nil || host == "" || net.ParseIP(host) == nil {
		return "", errors.New("invalid IP listen address")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != portText {
		return "", errors.New("invalid TCP port")
	}
	if loopback && !net.ParseIP(host).IsLoopback() {
		return "", errors.New("health listener must be loopback-only")
	}
	return portText, nil
}

func run(ctx context.Context, cfg config) error {
	if ctx == nil || ctx.Err() != nil {
		return context.Canceled
	}
	db, err := sql.Open("pgx", cfg.databaseURL)
	if err != nil {
		return errors.New("authority database configuration rejected")
	}
	defer db.Close()
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(5 * time.Minute)

	startup, cancelStartup := context.WithTimeout(ctx, 5*time.Second)
	if err := db.PingContext(startup); err != nil {
		cancelStartup()
		if ctx.Err() != nil {
			return context.Canceled
		}
		return errors.New("authority database unavailable")
	}
	publisher, err := postgres.NewCheckedHostCRLAuthority(startup, db)
	cancelStartup()
	if err != nil {
		if ctx.Err() != nil {
			return context.Canceled
		}
		return errors.New("authority database login or effective privileges rejected")
	}
	service, err := httpapi.NewHostRevocationAnchorServiceFromDirectory(
		cfg.credentialDir,
		httpapi.HostRevocationAnchorServiceConfig{
			AnchorScope: cfg.scope,
			Listener: httpapi.HostRevocationAnchorListenerOptions{
				Scope:           cfg.scope,
				AttemptTimeout:  2 * time.Second,
				ShutdownTimeout: 5 * time.Second,
			},
		},
		httpapi.HostRevocationAnchorServiceDependencies{
			CheckpointAuthority: publisher,
			Now:                 time.Now,
		},
	)
	if err != nil {
		return errors.New("authority service credential or composition validation failed")
	}
	if ctx.Err() != nil {
		return context.Canceled
	}
	signingListener, err := net.Listen("tcp", cfg.listenAddr)
	if err != nil {
		return errors.New("authority signing listener could not bind")
	}
	healthListener, err := net.Listen("tcp", cfg.healthAddr)
	if err != nil {
		_ = signingListener.Close()
		return errors.New("authority loopback health listener could not bind")
	}
	return serveAuthorityListeners(ctx, service, signingListener, healthListener)
}

// serveAuthorityListeners owns both listeners after admission. Cancellation
// stops new signing requests, cancels in-flight reads and drains both servers
// under one bounded shutdown deadline.
func serveAuthorityListeners(ctx context.Context, service *httpapi.HostRevocationAnchorListener, signingListener, healthListener net.Listener) error {
	if ctx == nil || ctx.Err() != nil || service == nil || signingListener == nil || healthListener == nil {
		return errors.New("invalid independent authority listener lifecycle")
	}
	serviceCtx, stop := context.WithCancel(ctx)
	defer stop()
	healthServer := &http.Server{
		Handler:           service.HealthHandler(),
		ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout:       3 * time.Second,
		WriteTimeout:      3 * time.Second,
		IdleTimeout:       10 * time.Second,
		MaxHeaderBytes:    8 * 1024,
	}
	serveDone := make(chan error, 1)
	healthDone := make(chan error, 1)
	go func() { serveDone <- service.Serve(serviceCtx, signingListener) }()
	go func() { healthDone <- healthServer.Serve(healthListener) }()
	slog.Info("independent host revocation authority started",
		"listen_addr", signingListener.Addr().String(),
		"health_addr", healthListener.Addr().String(),
	)

	var runErr error
	serveReceived, healthReceived := false, false
	select {
	case <-ctx.Done():
	case err := <-serveDone:
		serveReceived = true
		if ctx.Err() == nil {
			if err == nil {
				runErr = errors.New("authority signing listener stopped unexpectedly")
			} else {
				runErr = err
			}
		}
	case err := <-healthDone:
		healthReceived = true
		if ctx.Err() == nil {
			if err == nil || errors.Is(err, http.ErrServerClosed) {
				runErr = errors.New("authority health listener stopped unexpectedly")
			} else {
				runErr = err
			}
		}
	}
	stop()
	drain, cancelDrain := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancelDrain()
	if err := healthServer.Shutdown(drain); err != nil {
		_ = healthServer.Close()
		if runErr == nil {
			runErr = errors.New("authority health listener shutdown failed")
		}
	}
	if !serveReceived {
		select {
		case err := <-serveDone:
			if err != nil && runErr == nil {
				runErr = err
			}
		case <-drain.Done():
			if runErr == nil {
				runErr = errors.New("authority signing listener shutdown deadline exceeded")
			}
		}
	}
	if !healthReceived {
		select {
		case err := <-healthDone:
			if err != nil && !errors.Is(err, http.ErrServerClosed) && runErr == nil {
				runErr = err
			}
		case <-drain.Done():
			if runErr == nil {
				runErr = errors.New("authority health listener shutdown deadline exceeded")
			}
		}
	}
	return runErr
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: host-anchor
       host-anchor --help
       host-anchor --version

Independent host revocation CRL anchor signer.
Required environment variables:
  CCP_HOST_ANCHOR_DATABASE_URL
  CCP_HOST_ANCHOR_CREDENTIAL_DIR
  CCP_HOST_ANCHOR_SCOPE
  CCP_HOST_ANCHOR_LISTEN_ADDR
  CCP_HOST_ANCHOR_HEALTH_ADDR`)
}

func main() {
	if args := os.Args[1:]; len(args) != 0 {
		if len(args) == 1 {
			switch args[0] {
			case "-h", "--help":
				printUsage(os.Stdout)
				return
			case "-version", "--version":
				fmt.Println(buildinfo.Line("host-anchor"))
				return
			}
		}
		fmt.Fprintln(os.Stderr, "host-anchor does not accept arguments other than standalone help or version.")
		printUsage(os.Stderr)
		os.Exit(2)
	}

	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		slog.Error("invalid independent authority configuration", "error", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, cfg); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("independent authority process failed", "error", err)
		os.Exit(1)
	}
}
