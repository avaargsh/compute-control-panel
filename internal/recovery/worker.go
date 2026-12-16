// Package recovery coordinates durable provider execution and inspect-first
// recovery. Recovery itself never issues provider mutations; the separate
// DeleteDispatcher handles only committed ordinary Workload DELETE events.
// Neither component schedules GPU resources or exposes a public endpoint.
package recovery

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

var (
	ErrUnregisteredProvider        = errors.New("compute provider is not registered for execution or recovery")
	ErrProviderFingerprintMismatch = errors.New("provider registry fingerprint mismatch")
	ErrInvalidConfiguration        = errors.New("invalid recovery worker configuration")
)

// Journal is the durable ComputeOperation authority. The worker never writes
// operation state directly and never treats an external acknowledgement as
// proof of the provider resource's final state.
type Journal interface {
	GetOperation(context.Context, string, string) (operation.Operation, error)
	GetProvider(context.Context, string) (postgres.ProviderRecord, error)
	ExpireOperationLease(context.Context, string, string, uint64) (operation.Operation, error)
	BeginOperationReconciliation(context.Context, string, string, uint64, string, uint64, string, time.Duration) (operation.Operation, error)
	ReconcileOperation(context.Context, string, string, uint64, string, uint64, postgres.InspectionEvidence) (operation.Operation, error)
}

// RegisteredProvider is configured by a trusted bootstrap, not by an API
// caller. Source and adapter version are audit labels, not cryptographic
// attestations; real provider authentication remains a production gate.
type RegisteredProvider struct {
	Adapter          provider.Adapter
	ClusterScope     string
	Source           string
	AdapterVersion   string
	CapabilityDigest string
}

type Worker struct {
	journal   Journal
	providers map[string]RegisteredProvider
}

func NewWorker(journal Journal, providers map[string]RegisteredProvider) (*Worker, error) {
	if journal == nil {
		return nil, ErrInvalidConfiguration
	}
	copyOfProviders, err := validatedProviders(providers)
	if err != nil {
		return nil, err
	}
	return &Worker{journal: journal, providers: copyOfProviders}, nil
}

func validatedProviders(providers map[string]RegisteredProvider) (map[string]RegisteredProvider, error) {
	copyOfProviders := make(map[string]RegisteredProvider, len(providers))
	for providerID, registered := range providers {
		if !validLabel(providerID) || registered.Adapter == nil ||
			!validLabel(registered.ClusterScope) || !validLabel(registered.Source) ||
			!validLabel(registered.AdapterVersion) || !validCapabilityDigest(registered.CapabilityDigest) {
			return nil, ErrInvalidConfiguration
		}
		copyOfProviders[providerID] = registered
	}
	return copyOfProviders, nil
}

func validLabel(value string) bool {
	return value != "" && value == strings.TrimSpace(value) && len(value) <= 256
}

func validCapabilityDigest(value string) bool {
	if !strings.HasPrefix(value, "sha256:") || len(value) != len("sha256:")+64 || value != strings.ToLower(value) {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(value, "sha256:"))
	return err == nil
}

// RecoverUnknown performs a bounded, single-shot recovery attempt. It accepts
// a durable UNKNOWN or an expired lease, fences its previous owner, and uses
// ONLY Provider.Inspect. Any provider or persistence failure leaves a leased
// RECONCILING state until expiry; another worker cannot blindly re-dispatch.
// This is a library entry point, not an externally reachable API operation.
func (w *Worker) RecoverUnknown(ctx context.Context, tenantID, operationID, owner string, ttl time.Duration) (operation.Operation, error) {
	if !validLabel(tenantID) || !validLabel(operationID) || !validLabel(owner) || !operation.ValidLeaseTTL(ttl) {
		return operation.Operation{}, operation.ErrInvalid
	}
	current, err := w.journal.GetOperation(ctx, tenantID, operationID)
	if err != nil {
		return operation.Operation{}, err
	}
	registered, err := registeredProvider(ctx, w.journal, w.providers, current.ProviderID)
	if err != nil {
		return operation.Operation{}, err
	}

	switch current.Status {
	case operation.Unknown:
		// Already lost its lease. It must be inspected, never replayed.
	case operation.Leased, operation.InFlight, operation.Reconciling:
		// PostgreSQL decides whether the old lease has expired. An active
		// lease returns ErrLeaseActive, which is safe to retry after expiry.
		current, err = w.journal.ExpireOperationLease(ctx, tenantID, operationID, current.Version)
		if err != nil {
			return operation.Operation{}, err
		}
	default:
		return operation.Operation{}, operation.ErrTransition
	}

	claimed, err := w.journal.BeginOperationReconciliation(
		ctx, tenantID, operationID, current.Version, "", 0, owner, ttl)
	if err != nil {
		return operation.Operation{}, err
	}
	request := provider.Request{
		OperationID:       claimed.ID,
		TenantID:          claimed.TenantID,
		WorkloadID:        claimed.WorkloadID,
		ProviderID:        claimed.ProviderID,
		IdempotencyKey:    claimed.IdempotencyKey,
		RequestDigest:     claimed.RequestDigest,
		DesiredGeneration: claimed.Generation,
		Kind:              claimed.Kind,
		TargetResourceID:  claimed.TargetResourceID,
		TargetResourceUID: claimed.TargetResourceUID,
	}
	if err := request.Validate(); err != nil {
		return operation.Operation{}, fmt.Errorf("invalid durable recovery request: %w", err)
	}
	obs, err := registered.Adapter.Inspect(ctx, request)
	if err != nil {
		return operation.Operation{}, fmt.Errorf("authoritative provider inspect failed: %w", err)
	}
	observationID, err := randomID("provider-inspection-")
	if err != nil {
		return operation.Operation{}, err
	}
	eventID, err := randomID("compute-event-")
	if err != nil {
		return operation.Operation{}, err
	}
	next, err := w.journal.ReconcileOperation(ctx, tenantID, operationID,
		claimed.Version, owner, claimed.FenceToken, postgres.InspectionEvidence{
			ObservationID:  observationID,
			EventID:        eventID,
			CorrelationID:  "provider-inspection-" + claimed.ID,
			Source:         registered.Source,
			AdapterVersion: registered.AdapterVersion,
			Observation:    obs,
		})
	if err != nil {
		return operation.Operation{}, fmt.Errorf("persist provider inspection: %w", err)
	}
	return next, nil
}

// Bind trusted bootstrap labels to the immutable, durable Provider record
// before taking a lease or making an external call. These are consistency
// checks, not authentication of the remote source.
func registeredProvider(ctx context.Context, journal Journal, providers map[string]RegisteredProvider, providerID string) (RegisteredProvider, error) {
	registered, ok := providers[providerID]
	if !ok {
		return RegisteredProvider{}, ErrUnregisteredProvider
	}
	binding, err := journal.GetProvider(ctx, providerID)
	if errors.Is(err, sql.ErrNoRows) {
		return RegisteredProvider{}, ErrUnregisteredProvider
	}
	if err != nil {
		return RegisteredProvider{}, fmt.Errorf("read Provider registry for execution: %w", err)
	}
	if binding.ProviderID != providerID ||
		binding.ClusterScope != registered.ClusterScope ||
		binding.AdapterSource != registered.Source ||
		binding.AdapterVersion != registered.AdapterVersion ||
		binding.CapabilityDigest != registered.CapabilityDigest {
		return RegisteredProvider{}, ErrProviderFingerprintMismatch
	}

	return registered, nil
}

func randomID(prefix string) (string, error) {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", fmt.Errorf("generate recovery event identity: %w", err)
	}
	return prefix + hex.EncodeToString(bytes[:]), nil
}

var _ Journal = (*postgres.Repository)(nil)
