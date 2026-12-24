// Package workloadintent contains the shared Workload v1 wire-intent contract.
// It owns no storage, authorization decisions, or provider effects.
package workloadintent

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/avaargsh/compute-control-panel/internal/identity"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	APIVersion    = "compute.platform/v1"
	MaxCreateBody = 1 << 20
)

var workloadCPUDecimal = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

type WorkloadOwnerRef struct {
	Service      string `json:"service"`
	ResourceType string `json:"resource_type"`
	ResourceID   string `json:"resource_id"`
}

type WorkloadComputeProfileRef struct {
	ID       string `json:"id"`
	Revision string `json:"revision"`
}

type WorkloadAcceleratorRequest struct {
	Vendor string `json:"vendor"`
	Model  string `json:"model"`
	Count  int    `json:"count"`
}

type WorkloadResourcesRequest struct {
	CPU          string                       `json:"cpu"`
	Memory       string                       `json:"memory"`
	Accelerators []WorkloadAcceleratorRequest `json:"accelerators,omitempty"`
	Storage      *string                      `json:"storage,omitempty"`
}

type WorkloadConstraintsRequest struct {
	PoolSelector       map[string]string `json:"pool_selector,omitempty"`
	MaxDurationSeconds *int              `json:"max_duration_seconds,omitempty"`
}

type WorkloadAuthorizationRequest struct {
	GuardOperationID string `json:"guard_operation_id"`
	PermitRef        string `json:"permit_ref"`
	ActionHash       string `json:"action_hash"`
	Audience         string `json:"audience"`
}

type WorkloadCreateRequest struct {
	APIVersion        string                        `json:"api_version"`
	ProjectID         string                        `json:"project_id"`
	OwnerRef          WorkloadOwnerRef              `json:"owner_ref"`
	ComputeProfileRef *WorkloadComputeProfileRef    `json:"compute_profile_ref,omitempty"`
	Resources         *WorkloadResourcesRequest     `json:"resources,omitempty"`
	Constraints       *WorkloadConstraintsRequest   `json:"constraints,omitempty"`
	Authorization     *WorkloadAuthorizationRequest `json:"authorization,omitempty"`
}

// ValidateExactAuthorizationKeys rejects case aliases that encoding/json
// otherwise accepts, even with DisallowUnknownFields. The token validator
// remains responsible for duplicate exact keys and nulls before decoding.
func ValidateExactAuthorizationKeys(body []byte) error {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return err
	}
	for key := range root {
		if key != "authorization" && strings.EqualFold(key, "authorization") {
			return errors.New("noncanonical authorization field")
		}
	}
	raw, ok := root["authorization"]
	if !ok {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for key := range fields {
		switch key {
		case "guard_operation_id", "permit_ref", "action_hash", "audience":
		default:
			return errors.New("unknown or noncanonical delegated authorization field")
		}
	}
	return nil
}

// ErrInvalidJSON preserves the HTTP invalid-JSON error classification.
var ErrInvalidJSON = errors.New("malformed Workload JSON")

// NormalizeCreate is the single v1 decoder. It returns the typed request and
// normalized intent bytes, excluding transient authorization.
func NormalizeCreate(body []byte) (WorkloadCreateRequest, []byte, error) {
	if err := ValidateJSONTokens(body); err != nil {
		return WorkloadCreateRequest{}, nil, fmt.Errorf("%w: %v", ErrInvalidJSON, err)
	}
	if err := ValidateExactAuthorizationKeys(body); err != nil {
		return WorkloadCreateRequest{}, nil, err
	}
	var request WorkloadCreateRequest
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return WorkloadCreateRequest{}, nil, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return WorkloadCreateRequest{}, nil, errors.New("multiple JSON values")
		}
		return WorkloadCreateRequest{}, nil, err
	}
	if err := ValidateCreate(request); err != nil {
		return WorkloadCreateRequest{}, nil, err
	}
	// Authorization is a transient proof over the intent, not part of the
	// desired Workload state or idempotency identity. It is neither persisted
	// nor included in the request digest, allowing a renewed Permit to replay
	// the same idempotent Workload safely.
	intent := request
	intent.Authorization = nil
	normalized, err := json.Marshal(intent)
	if err != nil {
		return WorkloadCreateRequest{}, nil, err
	}
	return request, normalized, nil
}

func ValidateCreate(request WorkloadCreateRequest) error {
	if request.APIVersion != APIVersion ||
		strings.TrimSpace(request.ProjectID) == "" || utf8.RuneCountInString(request.ProjectID) > 256 ||
		strings.TrimSpace(request.OwnerRef.ResourceID) == "" || utf8.RuneCountInString(request.OwnerRef.ResourceID) > 256 {
		return errors.New("missing, oversized or unsupported Workload fields")
	}
	if !((request.OwnerRef.Service == "agent-runtime" && request.OwnerRef.ResourceType == "run") ||
		(request.OwnerRef.Service == "sandbox-provider" && request.OwnerRef.ResourceType == "sandbox-claim") ||
		(request.OwnerRef.Service == identity.NativeBatchService && request.OwnerRef.ResourceType == identity.NativeBatchResourceType)) {
		return errors.New("unsupported Workload owner reference")
	}
	if (request.ComputeProfileRef == nil) == (request.Resources == nil) {
		return errors.New("exactly one compute_profile_ref or resources object is required")
	}
	if profile := request.ComputeProfileRef; profile != nil {
		if strings.TrimSpace(profile.ID) == "" || utf8.RuneCountInString(profile.ID) > 256 ||
			strings.TrimSpace(profile.Revision) == "" || utf8.RuneCountInString(profile.Revision) > 128 {
			return errors.New("invalid compute profile reference")
		}
	}
	if resources := request.Resources; resources != nil {
		if !workloadCPUDecimal.MatchString(resources.CPU) ||
			strings.TrimSpace(resources.Memory) == "" || utf8.RuneCountInString(resources.Memory) > 64 {
			return errors.New("invalid CPU or memory resource requirement")
		}
		if resources.Storage != nil && strings.TrimSpace(*resources.Storage) == "" {
			return errors.New("invalid storage resource requirement")
		}
		for _, accelerator := range resources.Accelerators {
			if strings.TrimSpace(accelerator.Vendor) == "" || strings.TrimSpace(accelerator.Model) == "" || accelerator.Count <= 0 {
				return errors.New("invalid accelerator requirement")
			}
		}
	}
	if request.Constraints != nil {
		if request.Constraints.MaxDurationSeconds != nil && *request.Constraints.MaxDurationSeconds <= 0 {
			return errors.New("invalid max duration")
		}
		for k, v := range request.Constraints.PoolSelector {
			if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
				return errors.New("invalid pool selector")
			}
		}
	}
	return ValidateAuthorization(request.Authorization)
}

func ValidateAuthorization(auth *WorkloadAuthorizationRequest) error {
	if auth != nil {
		if strings.TrimSpace(auth.GuardOperationID) == "" || utf8.RuneCountInString(auth.GuardOperationID) > 256 ||
			strings.TrimSpace(auth.PermitRef) == "" || utf8.RuneCountInString(auth.PermitRef) > 256 ||
			!ValidDigest(auth.ActionHash) ||
			auth.Audience != "compute-control-panel" {
			return errors.New("invalid delegated authorization reference")
		}
	}
	return nil
}

// ValidateJSONTokens enforces JSON-level Workload v1 invariants
// before the typed decoder collapses explicit nulls into zero/nil values.
// The v1 JSON Schema admits omission of optional properties but no null
// values anywhere in the request tree.
func ValidateJSONTokens(body []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := consumeJSONValue(decoder); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("trailing JSON value")
		}
		return err
	}
	return nil
}

func consumeJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if token == nil {
		return errors.New("explicit JSON null is not valid for Workload v1")
	}
	delim, isDelim := token.(json.Delim)
	if !isDelim {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return errors.New("object key is not a string")
			}
			if _, exists := seen[key]; exists {
				return errors.New("duplicate JSON object key")
			}
			seen[key] = struct{}{}
			if err := consumeJSONValue(decoder); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim('}') {
			return errors.New("unterminated JSON object")
		}
	case '[':
		for decoder.More() {
			if err := consumeJSONValue(decoder); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim(']') {
			return errors.New("unterminated JSON array")
		}
	default:
		return errors.New("unexpected JSON delimiter")
	}
	return nil
}

func ValidDigest(value string) bool {
	if !strings.HasPrefix(value, "sha256:") || len(value) != len("sha256:")+64 {
		return false
	}
	digest := strings.TrimPrefix(value, "sha256:")
	if strings.ToLower(digest) != digest {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}
