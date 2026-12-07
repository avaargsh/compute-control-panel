package facility

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// MappingPin binds a reviewed mapping to one exact topology snapshot.
// A caller must authenticate this snapshot independently.
type MappingPin struct {
	FacilityID, TopologyRevision, TopologyDigest string
}

type ScopeKind string

const (
	ScopeFacility      ScopeKind = "facility"
	ScopeRack          ScopeKind = "rack"
	ScopePowerDomain   ScopeKind = "power-domain"
	ScopeCoolingDomain ScopeKind = "cooling-domain"
	ScopeCDU           ScopeKind = "cdu"
)

// ConstraintScope is a facility-local electrical or thermal constraint.
// A CDU requires the exact source/resource pair, never its display name.
type ConstraintScope struct {
	Kind     ConstraintKind
	Scope    ScopeKind
	ID       string
	SourceID string
}

type MappingEntry struct {
	Scope  ConstraintScope
	Domain Domain
}

var ErrInvalidCanonicalMapping = errors.New("facility canonical mapping unproven")

// CanonicalMapping is immutable after construction. It is an identity
// translation only, not topology issuance, capacity accounting or admission.
type CanonicalMapping struct {
	pin     MappingPin
	domains map[ConstraintScope]Domain
	digest  string
}

func mappingID(s string) bool {
	if len(s) == 0 || len(s) > 256 {
		return false
	}
	for i, c := range s {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		if i == 0 || !strings.ContainsRune("._:-", c) {
			return false
		}
	}
	return true
}

func (p MappingPin) valid() bool {
	if !mappingID(p.FacilityID) || !mappingID(p.TopologyRevision) || len(p.TopologyDigest) != 71 || !strings.HasPrefix(p.TopologyDigest, "sha256:") {
		return false
	}
	for _, c := range p.TopologyDigest[7:] {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

func (s ConstraintScope) valid() bool {
	switch s.Scope {
	case ScopeFacility:
		return (s.Kind == Power || s.Kind == Cooling) && s.ID == "" && s.SourceID == ""
	case ScopeRack, ScopePowerDomain:
		return s.Kind == Power && mappingID(s.ID) && s.SourceID == ""
	case ScopeCoolingDomain:
		return s.Kind == Cooling && mappingID(s.ID) && s.SourceID == ""
	case ScopeCDU:
		return s.Kind == Cooling && mappingID(s.ID) && mappingID(s.SourceID)
	default:
		return false
	}
}

// NewCanonicalMapping accepts a reviewed one-to-one map. Aliases are rejected
// until a separately reviewed alias and accounting policy exists.
func NewCanonicalMapping(pin MappingPin, entries []MappingEntry) (*CanonicalMapping, error) {
	if !pin.valid() || len(entries) == 0 || len(entries) > 4096 {
		return nil, ErrInvalidCanonicalMapping
	}
	m := &CanonicalMapping{pin: pin, domains: make(map[ConstraintScope]Domain, len(entries))}
	seen := make(map[Domain]bool, len(entries))
	var power, cooling bool
	for _, entry := range entries {
		if !entry.Scope.valid() || entry.Domain.Kind != entry.Scope.Kind || !mappingID(entry.Domain.ID) || seen[entry.Domain] {
			return nil, ErrInvalidCanonicalMapping
		}
		if _, exists := m.domains[entry.Scope]; exists {
			return nil, ErrInvalidCanonicalMapping
		}
		m.domains[entry.Scope] = entry.Domain
		seen[entry.Domain] = true
		power = power || entry.Domain.Kind == Power
		cooling = cooling || entry.Domain.Kind == Cooling
	}
	if !power || !cooling {
		return nil, ErrInvalidCanonicalMapping
	}
	// Canonical content is independent of caller order and immutable after
	// construction. The explicit version separates this digest from other
	// topology and budget receipt formats.
	ordered := slices.Clone(entries)
	slices.SortFunc(ordered, func(a, b MappingEntry) int {
		for _, pair := range [][2]string{
			{string(a.Scope.Kind), string(b.Scope.Kind)},
			{string(a.Scope.Scope), string(b.Scope.Scope)},
			{a.Scope.ID, b.Scope.ID},
			{a.Scope.SourceID, b.Scope.SourceID},
		} {
			if n := strings.Compare(pair[0], pair[1]); n != 0 {
				return n
			}
		}
		return 0
	})
	payload, err := json.Marshal(struct {
		Version string
		Pin     MappingPin
		Entries []MappingEntry
	}{Version: "ccp-facility-mapping-v1", Pin: pin, Entries: ordered})
	if err != nil {
		return nil, ErrInvalidCanonicalMapping
	}
	sum := sha256.Sum256(payload)
	m.digest = "sha256:" + hex.EncodeToString(sum[:])
	return m, nil
}

// Digest identifies the exact mapping content; it is NOT an authorization.
func (m *CanonicalMapping) Digest() string {
	if m == nil {
		return ""
	}
	return m.digest
}

// ResolveApproved requires a digest obtained from an independent reviewed
// mapping authority. Passing a digest computed from the same untrusted
// mapping would not establish trust. Persistence and revocation checks
// belong to the authoritative transaction, not this pure helper.
func (m *CanonicalMapping) ResolveApproved(pin MappingPin, approvedDigest string, scopes []ConstraintScope) ([]Domain, error) {
	if approvedDigest == "" || m.Digest() != approvedDigest {
		return nil, ErrInvalidCanonicalMapping
	}
	return m.Resolve(pin, scopes)
}

// Resolve translates a caller-verified constraint roster, never infers it.
// The caller still must prove complete host/envelope coverage and fresh
// qualification under the authoritative reservation transaction.
func (m *CanonicalMapping) Resolve(pin MappingPin, scopes []ConstraintScope) ([]Domain, error) {
	if m == nil || !pin.valid() || m.pin != pin || len(scopes) == 0 || len(scopes) > 64 {
		return nil, ErrInvalidCanonicalMapping
	}
	seen := make(map[ConstraintScope]bool, len(scopes))
	out := make([]Domain, 0, len(scopes))
	var power, cooling bool
	for _, scope := range scopes {
		domain, ok := m.domains[scope]
		if !scope.valid() || !ok || seen[scope] {
			return nil, ErrInvalidCanonicalMapping
		}
		seen[scope] = true
		out = append(out, domain)
		power = power || domain.Kind == Power
		cooling = cooling || domain.Kind == Cooling
	}
	if !power || !cooling {
		return nil, ErrInvalidCanonicalMapping
	}
	slices.SortFunc(out, func(a, b Domain) int {
		if n := strings.Compare(a.ID, b.ID); n != 0 {
			return n
		}
		return strings.Compare(string(a.Kind), string(b.Kind))
	})
	return out, nil
}

// ResolveApprovedEntries preserves each exact scope-to-domain association
// after validating the approved digest and the complete supplied roster.
// The returned order matches the supplied scopes, not the sorted domain set.
func (m *CanonicalMapping) ResolveApprovedEntries(pin MappingPin, approvedDigest string, scopes []ConstraintScope) ([]MappingEntry, error) {
	if _, err := m.ResolveApproved(pin, approvedDigest, scopes); err != nil {
		return nil, err
	}
	entries := make([]MappingEntry, len(scopes))
	for i, scope := range scopes {
		entries[i] = MappingEntry{Scope: scope, Domain: m.domains[scope]}
	}
	return entries, nil
}
