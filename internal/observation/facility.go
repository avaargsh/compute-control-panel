package observation

import (
	"context"
	"errors"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

var (
	ErrFacilityTopologyInvalid  = errors.New("invalid or ambiguous facility topology")
	ErrFacilityScopeMismatch    = errors.New("facility host scope mismatch")
	ErrFacilityIdentityUnproven = errors.New("facility host identity observation unproven")
)

// FacilityHostRoute is independently provisioned operator configuration. It
// binds one existing HostIdentity scope to a specific Redfish reader and
// facility-local topology IDs. Multiple racks may share a domain, and a host
// may belong to multiple domains. This is NOT a new enrollment authority.
// Do not derive routes from BMC-reported names, hostnames or tenant input.
type FacilityHostRoute struct {
	Host                             hostidentity.ObservationScope
	FacilityID, RackID               string
	PowerDomainIDs, CoolingDomainIDs []string
	Redfish                          *RedfishReader
}

type facilityHostKey struct{ tenant, provider, host string }

func facilityKey(s hostidentity.ObservationScope) facilityHostKey {
	return facilityHostKey{s.TenantID, s.ProviderID, s.HostID}
}

// FacilityTopology is one immutable configuration snapshot, with no database
// writes, network calls at construction, automatic host adoption or scheduler
// effects. Callers must separately authorize the consumer and verify physical
// route assignments. It deliberately is not an API or persistent registry.
type FacilityTopology struct {
	revision string
	routes   map[facilityHostKey]FacilityHostRoute
	cooling  map[facilityCoolingKey][]FacilityCDURoute
}

func NewFacilityTopology(revision string, input []FacilityHostRoute, cdus []FacilityCDURoute) (*FacilityTopology, error) {
	if !redfishID.MatchString(revision) || len(input) == 0 {
		return nil, ErrFacilityTopologyInvalid
	}
	t := &FacilityTopology{revision: revision, routes: make(map[facilityHostKey]FacilityHostRoute, len(input))}
	nodes := make(map[[4]string]bool, len(input))
	chassis := make(map[[2]string]bool, len(input))
	origins := make(map[string]string)
	sources := make(map[string]string)
	for _, r := range input {
		if !r.Host.Valid() || !redfishID.MatchString(r.FacilityID) || !redfishID.MatchString(r.RackID) ||
			r.Redfish == nil || r.Redfish.client == nil {
			return nil, ErrFacilityTopologyInvalid
		}
		var ok bool
		r.PowerDomainIDs, ok = canonicalDomains(r.PowerDomainIDs)
		if !ok {
			return nil, ErrFacilityTopologyInvalid
		}
		r.CoolingDomainIDs, ok = canonicalDomains(r.CoolingDomainIDs)
		if !ok {
			return nil, ErrFacilityTopologyInvalid
		}
		key := facilityKey(r.Host)
		node := [4]string{r.Host.TenantID, r.Host.ProviderID, r.Host.ClusterScope, r.Host.NodeUID}
		origin, ok := canonicalFacilityOrigin(r.Redfish.endpoint)
		if !ok {
			return nil, ErrFacilityTopologyInvalid
		}
		source := r.Redfish.sourceID
		physicalRoute := [2]string{origin, r.Redfish.chassisID}
		if _, exists := t.routes[key]; exists || nodes[node] || chassis[physicalRoute] ||
			(origins[origin] != "" && origins[origin] != source) || (sources[source] != "" && sources[source] != origin) {
			return nil, ErrFacilityTopologyInvalid
		}
		// Copy the reader value too: replacing the caller's pointer target
		// after construction must not change the provisioned source route.
		reader := *r.Redfish
		r.Redfish = &reader
		t.routes[key], nodes[node], chassis[physicalRoute] = r, true, true
		origins[origin], sources[source] = source, origin
	}
	if err := t.addCoolingRoutes(cdus, origins, sources); err != nil {
		return nil, err
	}
	return t, nil
}

// Canonicalization detects syntactic aliases, not DNS aliases or physical
// equipment identity. The operator still verifies the actual wiring.
func canonicalFacilityOrigin(endpoint string) (string, bool) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" {
		return "", false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return "", false
	}
	if ip := net.ParseIP(host); ip != nil {
		host = ip.String()
	}
	port := 443
	if u.Port() != "" {
		port, err = strconv.Atoi(u.Port())
		if err != nil || port < 1 || port > 65535 {
			return "", false
		}
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), true
}

func canonicalDomains(input []string) ([]string, bool) {
	if len(input) == 0 {
		return nil, false
	}
	out := slices.Clone(input)
	slices.Sort(out)
	for i, id := range out {
		if !redfishID.MatchString(id) || (i > 0 && out[i-1] == id) {
			return nil, false
		}
	}
	return out, true
}

// FacilityObservation correlates a BMC poll and a stable host-identity
// observation window to a provisioned topology revision. It does not establish
// physical attestation, meter accuracy, a sensor measurement timestamp, energy
// attribution, free capacity, or an admission/release permit.
type FacilityObservation struct {
	Host                                             hostidentity.ObservationScope
	TopologyRevision, FacilityID, RackID             string
	PowerDomainIDs, CoolingDomainIDs                 []string
	HostObservedBefore, HostObservedAfter, ExpiresAt time.Time
	Redfish                                          RedfishSnapshot
}

// CollectionFreshAt concerns the combined read window only, not sensor age.
func (o FacilityObservation) CollectionFreshAt(now time.Time) bool {
	return o.Host.Valid() && o.TopologyRevision != "" && !o.HostObservedBefore.IsZero() &&
		!o.Redfish.StartedAt.Before(o.HostObservedBefore) && !o.HostObservedAfter.Before(o.Redfish.FinishedAt) &&
		!now.Before(o.HostObservedAfter) && now.Before(o.ExpiresAt) && o.Redfish.CollectionFreshAt(now)
}

// Observe accepts only an exact provisioned scope, and brackets a direct BMC
// GET with two independently authorized HostLiveness reads. The caller must
// supply the existing trusted heartbeat/Node-Lease reader, not tenant data;
// the database, Kubernetes and collector clocks must share a verified time
// basis. The bracket rejects changed receipts; it is not an atomic transaction
// or an authorization credential. The underlying raw reader remains usable
// independently when host liveness cannot be corroborated.
func (t *FacilityTopology) Observe(ctx context.Context, expected hostidentity.ObservationScope,
	readLiveness func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLiveness, error)) (FacilityObservation, error) {
	var zero FacilityObservation
	if t == nil || ctx == nil || readLiveness == nil {
		return zero, ErrFacilityTopologyInvalid
	}
	route, found := t.routes[facilityKey(expected)]
	if !expected.Valid() || !found || route.Host != expected {
		return zero, ErrFacilityScopeMismatch
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if ctx.Err() != nil {
		return zero, ErrFacilityIdentityUnproven
	}
	started := time.Now().UTC()
	before, err := readLiveness(ctx, expected)
	if err != nil || ctx.Err() != nil {
		return zero, ErrFacilityIdentityUnproven
	}
	first, ok := before.Receipt()
	if !ok {
		return zero, ErrFacilityIdentityUnproven
	}
	firstAt, firstExpiry, ok := first.Window(expected, time.Now().UTC())
	if !ok || firstAt.Before(started) {
		return zero, ErrFacilityIdentityUnproven
	}
	ctx, cancelWindow := context.WithDeadline(ctx, firstExpiry)
	defer cancelWindow()
	snapshot, err := route.Redfish.Collect(ctx)
	if err != nil {
		return zero, err
	}
	if snapshot.StartedAt.Before(firstAt) || ctx.Err() != nil {
		return zero, ErrFacilityIdentityUnproven
	}
	recheckStarted := time.Now().UTC()
	after, err := readLiveness(ctx, expected)
	if err != nil || ctx.Err() != nil {
		return zero, ErrFacilityIdentityUnproven
	}
	second, ok := after.Receipt()
	if !ok {
		return zero, ErrFacilityIdentityUnproven
	}
	now := time.Now().UTC()
	secondAt, _, ok := second.Window(expected, now)
	if !ok || secondAt.Before(recheckStarted) || secondAt.Before(snapshot.FinishedAt) {
		return zero, ErrFacilityIdentityUnproven
	}
	stable, ok := hostidentity.RecheckHostLivenessReceipt(expected, first, second, now)
	if !ok {
		return zero, ErrFacilityIdentityUnproven
	}
	_, hostExpiry, ok := stable.Window(expected, now)
	if !ok || !snapshot.CollectionFreshAt(now) {
		return zero, ErrFacilityIdentityUnproven
	}
	expires := hostExpiry
	if snapshot.ExpiresAt.Before(expires) {
		expires = snapshot.ExpiresAt
	}
	result := FacilityObservation{Host: expected, TopologyRevision: t.revision, FacilityID: route.FacilityID, RackID: route.RackID,
		PowerDomainIDs: slices.Clone(route.PowerDomainIDs), CoolingDomainIDs: slices.Clone(route.CoolingDomainIDs),
		HostObservedBefore: firstAt, HostObservedAfter: secondAt, ExpiresAt: expires, Redfish: snapshot}
	if !result.CollectionFreshAt(now) {
		return zero, ErrFacilityIdentityUnproven
	}
	return result, nil
}
