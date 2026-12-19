// ccp-pd-cleanup consumes committed, exact-scope PD cleanup operations.
// It has no acceptance API, activation authority, or GPU release authority.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
	"github.com/avaargsh/compute-control-panel/internal/pdstaging"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

const usage = "Usage: ccp-pd-cleanup --config /absolute/path/worker.json | --version | --help"

type config struct {
	TenantID                  string `json:"tenant_id"`
	ProjectID                 string `json:"project_id"`
	OwnerService              string `json:"owner_service"`
	OwnerResourceType         string `json:"owner_resource_type"`
	OwnerResourceID           string `json:"owner_resource_id"`
	ProviderID                string `json:"provider_id"`
	PoolID                    string `json:"pool_id"`
	WorkerID                  string `json:"worker_id"`
	Namespace                 string `json:"namespace"`
	JobSetName                string `json:"jobset_name"`
	LocalQueue                string `json:"local_queue"`
	ResourceClaimTemplateName string `json:"resource_claim_template_name"`
	APIURL                    string `json:"api_url"`
	CAFile                    string `json:"ca_file"`
	TokenFile                 string `json:"token_file"`
	JournalDSNFile            string `json:"journal_dsn_file"`
	BindingDSNFile            string `json:"binding_dsn_file"`
	LeaseTTL                  string `json:"lease_ttl"`
	SweepInterval             string `json:"sweep_interval"`
}

var (
	errConfig     = errors.New("invalid worker configuration; expected explicit scope, absolute mounted file paths and bounded durations")
	errJournal    = errors.New("restricted cleanup journal startup failed")
	errBinding    = errors.New("restricted binding journal startup failed")
	errKubernetes = errors.New("Kubernetes HTTPS credential configuration invalid")
	dnsLabel      = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
)

// readFile bounds operator inputs and permits Kubernetes projected volume
// symlinks. No secret is printed, including on parse or startup failure.
func readFile(path string, limit int64) ([]byte, error) {
	if !filepath.IsAbs(path) || path != strings.TrimSpace(path) {
		return nil, errConfig
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errConfig
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errConfig
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errConfig
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(raw)) > limit || len(raw) == 0 {
		return nil, errConfig
	}
	return raw, nil
}

func loadConfig(path string) (config, time.Duration, time.Duration, error) {
	var c config
	raw, err := readFile(path, 64<<10)
	if err != nil {
		return c, 0, 0, errConfig
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&c); err != nil || decoder.Decode(new(any)) != io.EOF {
		return config{}, 0, 0, errConfig
	}
	for _, label := range []string{c.TenantID, c.ProjectID, c.OwnerService, c.OwnerResourceType, c.OwnerResourceID, c.ProviderID, c.PoolID, c.WorkerID} {
		if label == "" || label != strings.TrimSpace(label) || len(label) > 256 {
			return config{}, 0, 0, errConfig
		}
	}
	for _, name := range []string{c.Namespace, c.JobSetName, c.LocalQueue, c.ResourceClaimTemplateName} {
		if !dnsLabel.MatchString(name) {
			return config{}, 0, 0, errConfig
		}
	}
	for _, path := range []string{c.CAFile, c.TokenFile, c.JournalDSNFile, c.BindingDSNFile} {
		if !filepath.IsAbs(path) || path != strings.TrimSpace(path) {
			return config{}, 0, 0, errConfig
		}
	}
	ttl, err := time.ParseDuration(c.LeaseTTL)
	if err != nil || ttl < 5*time.Second || ttl > 5*time.Minute {
		return config{}, 0, 0, errConfig
	}
	interval, err := time.ParseDuration(c.SweepInterval)
	if err != nil || interval < 100*time.Millisecond || interval > ttl {
		return config{}, 0, 0, errConfig
	}
	return c, ttl, interval, nil
}

func readDSN(path string) (string, error) {
	raw, err := readFile(path, 16<<10)
	if err != nil {
		return "", errConfig
	}
	dsn := strings.TrimSpace(string(raw))
	if dsn == "" || strings.ContainsAny(dsn, "\r\n\x00") {
		return "", errConfig
	}
	return dsn, nil
}

func run(ctx context.Context, configPath string, logger *slog.Logger) error {
	c, ttl, interval, err := loadConfig(configPath)
	if err != nil {
		return err
	}
	journalDSN, err := readDSN(c.JournalDSNFile)
	if err != nil {
		return errJournal
	}
	bindingDSN, err := readDSN(c.BindingDSNFile)
	if err != nil || bindingDSN == journalDSN {
		return errBinding
	}
	// Validate the same pinned CA and rotating token client used by the
	// worker. This is local bootstrap, not an API/RBAC attestation.
	if _, err := provider.NewServiceAccountKubernetesObservationReader(c.APIURL, c.CAFile, c.TokenFile); err != nil {
		return errKubernetes
	}
	owner := postgres.PDIntentOwner{TenantID: c.TenantID, ProjectID: c.ProjectID, Service: c.OwnerService, ResourceType: c.OwnerResourceType, ResourceID: c.OwnerResourceID}
	bootstrap, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	repo, journal, err := postgres.OpenRestrictedPDCleanupRepository(bootstrap, journalDSN, owner, c.ProviderID, c.PoolID, c.Namespace+"/"+c.JobSetName)
	if err != nil {
		return errJournal
	}
	defer journal.Close()
	_, binding, err := provider.OpenDurablePostgresKueueJobBindingStore(bootstrap, bindingDSN)
	if err != nil {
		return errBinding
	}
	_ = binding.Close()
	cancel()
	worker, err := pdstaging.NewCleanupWorker(repo, owner, pdstaging.Config{
		APIURL: c.APIURL, CAPath: c.CAFile, TokenPath: c.TokenFile,
		Namespace: c.Namespace, LocalQueue: c.LocalQueue, ResourceClaimTemplateName: c.ResourceClaimTemplateName,
		BindingDSN: bindingDSN, TenantID: c.TenantID, ProjectID: c.ProjectID, ProviderID: c.ProviderID, PoolID: c.PoolID,
	}, c.WorkerID, c.JobSetName, ttl)
	if err != nil {
		return errConfig
	}
	logger.Info("pd_cleanup_worker_started")
	// One exact-scoped JobSet; no tenant discovery or unbounded batches.
	err = worker.RunSweep(ctx, 1, ttl, interval, func(page []pdstaging.CleanupWakeupResult, err error) {
		if err != nil && ctx.Err() == nil {
			logger.Warn("pd_cleanup_scan_failed")
		}
		for _, result := range page {
			if result.Err != nil {
				// Driver errors may include connection details. Never log them.
				logger.Warn("pd_cleanup_event_failed", "event_id", result.EventID)
				continue
			}
			logger.Info("pd_cleanup_event", "event_id", result.EventID, "status", string(result.Operation.Status))
		}
	})
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		logger.Info("pd_cleanup_worker_stopped")
		return nil
	}
	return errors.New("cleanup worker stopped unexpectedly")
}

func main() {
	args := os.Args[1:]
	if len(args) == 1 && buildinfo.VersionRequested(args) {
		fmt.Println(buildinfo.Line("ccp-pd-cleanup"))
		return
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Println(usage)
		return
	}
	if len(args) != 2 || args[0] != "--config" {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(ctx, args[1], logger); err != nil {
		if ctx.Err() != nil {
			logger.Info("pd_cleanup_worker_stopped")
			return
		}
		logger.Error("pd_cleanup_worker_failed", "reason", err.Error())
		os.Exit(1)
	}
}
