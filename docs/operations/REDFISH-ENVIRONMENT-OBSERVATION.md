# Energy & Thermal-aware infrastructure: Redfish observation and facility topology (Phases 1–2)

**Status:** experimental source-build CLI, unmounted read-only adapter and provisioned topology correlation candidate. Not production hardware validation, a facility controller, a Console API, or a scheduling/cost authority. This work is independent of the v0.1/v0.2 release candidates.

## Run a single observation

Use the repository Go toolchain (CI: Go 1.27.4). On a disposable BMC or a test server, provision a least-privilege account with GET-only access and install a separately verified CA. Use operator-controlled paths for both credential files; the password file should be readable only by the runner (e.g. mode 0600). Never pass a password in CLI arguments, URLs, source identifiers, logs or test evidence.

```sh
go build -o /tmp/redfish-observe ./cmd/redfish-observe
/tmp/redfish-observe \
  -endpoint https://bmc.example.invalid \
  -chassis Chassis1 -source bmc-lab-1 \
  -ca /path/to/trusted-ca.pem \
  -username ccp-readonly -password-file /path/to/password \
  -ttl 30s
```

The placeholder is not a real endpoint. The command is opt-in, not shipped by the normal Makefile or release bundle. It performs only `GET /redfish/v1/Chassis/{ChassisID}/EnvironmentMetrics`, with TLS server verification, Basic authentication, explicit CA roots, no environment proxy, no redirects, an overall deadline of at most five seconds, and a 64 KiB response body bound. It rejects unexpected resource identities and schema types, duplicate consumed JSON keys, and malformed readings. It reports a coarse error with no upstream body/credentials. No BMC discovery, OEM fallbacks or write methods are enabled.

## Meaning of the result

| Field | Meaning / limit |
|---|---|
| `source_id`, `chassis_id`, `resource_uri`, `schema` | Configured BMC route and response resource identity; not an attested HostIdentity, Node UID or rack identifier |
| `body_sha256` | SHA-256 of the HTTP response body as read by the collector; not a signature, raw evidence store, or sensor calibration proof |
| `power_watts.value` | BMC-reported chassis power in W, including an explicit zero; never summed with a GPU power reading |
| `temperature_celsius.value` | BMC-reported chassis temperature in °C; not necessarily inlet, GPU junction or water temperature |
| `data_source_uri` | Optional BMC sensor link; retained but never followed |
| `started_at`, `finished_at`, `expires_at` | Local collection window; expiry is fail-closed at the boundary. Redfish excerpts carry no independently verified measurement time here. A fresh poll does not prove a fresh sensor sample. |

Omitted or null sensor readings stay absent; they do not become zero. The collector does not invent values, assume unsupported sensors, substitute GPU readings, or aggregate across uncertain power domains. A successful poll may contain no readings. Non-2xx responses, including unsupported endpoint 404, do not trigger a fallback to legacy Power/Thermal APIs.

DMTF schema reference: [DSP0268 2025.3, EnvironmentMetrics](https://redfish.dmtf.org/schemas/v1/DSP0268_2025.3.html). Support for the legacy `Power`/`Thermal` schemas and vendor-specific endpoints is intentionally deferred until device compatibility is established.

## Phase 2: provisioned topology correlation

`internal/observation.NewFacilityTopology` builds an immutable, operator-provisioned routing snapshot identified by an explicit `TopologyRevision`. Each route joins the **existing** `hostidentity.ObservationScope` (tenant, provider, host, cluster scope and Node UID) to one configured Redfish reader (BMC source + chassis) and facility-local topology identifiers:

```
Facility (dc-1)
  Rack (rack-1) ── Host (tenant-a/provider-a/host-a/node-uid-a)
                         │
                         ├── Power domains: pdu-a, pdu-b
                         ├── Cooling domain: cdu-1
                         └── Redfish: bmc-1 / Chassis1
```

IDs in this example are synthetic. A host may have multiple power or cooling domains; multiple racks may share an upstream domain. IDs are qualified by facility and must be provisioned with independently verified physical wiring. No topology is inferred from BMC names or Node names. Duplicate host keys, duplicate scoped Node UIDs, duplicate canonical BMC origin/chassis routes, and inconsistent source/endpoint aliases invalidate the entire configuration. Multiple different chassis on the same BMC are permitted. Syntactic origin canonicalization does not discover DNS or network aliases: the operator must still verify physical identity, rack, domain membership, and provider-to-cluster mapping. Input domain slices and reader values are copied so caller mutation cannot repoint a provisioned route.

`FacilityTopology.Observe` accepts only the full expected scope and an independently authorized HostLiveness reader using the existing heartbeat and Kubernetes Node-Lease receipt contract. An exact scope mismatch stops before any source call. The sequence is:

1. Obtain a fresh bracketed HostLiveness receipt for the expected scope.
2. GET the configured Redfish chassis observation within that receipt's deadline.
3. Re-read the host evidence and compare the exact session epoch/sequence, recorded time, Node resourceVersion, Lease UID and Lease resourceVersion using `RecheckHostLivenessReceipt`.
4. Return the raw Redfish snapshot, scoped host/topology references, host read timestamps and the earliest source expiry. Cache reuse, clock/order errors, expiry, source failure and changed identity reject the whole correlation, not a partial result. A recheck cannot extend the first deadline.

This candidate is intentionally not mounted: the caller must provision the authorized source and separately enforce project access, route revision lifecycle, independently verified clocks and physical topology. An active heartbeat or Lease update during the bracket can result in a conservative rejection; no blind retry or relaxation is added. Raw `redfish-observe` remains useful when the host is offline, while the correlated result remains unavailable. A correlated poll is not proof of sensor freshness, metering accuracy, power capacity, physical GPU identity, or permission to execute an operation. No DCIM replacement, database enrollment, power aggregation, or scheduling integration is provided.

## Verification and subsequent work

```sh
GOTOOLCHAIN=local go test -race -count=1 ./internal/observation ./internal/hostidentity ./cmd/redfish-observe
GOTOOLCHAIN=local go vet ./internal/observation ./internal/hostidentity ./cmd/redfish-observe
```

Tests drive the adapter and CLI through a real local HTTPS server with synthetic Redfish responses: exact resource, explicit zero, optional readings, checksum, freshness and scope, malformed data, untrusted TLS, authentication/authorization failure, non-success status, no redirect, oversized response, cancellation, and required credential files. Topology tests reuse the existing bracketed receipt producer with synthetic heartbeat and Lease readers and a local HTTPS BMC fixture: multi-domain membership, shared domains, duplicate/alias detection, immutable configuration, scope mismatch, receipt replay, changed host/session/Lease evidence, expiry, cancellation, source failure, and no partial result. A green test does not prove a physical BMC or GPU supports the contract.

Next acceptance gates, in order:

1. Verify the read-only route and supported schema/units on real lab BMCs. Record firmware versions and independently compare the BMC power with a meter/PDU. Do not treat total chassis watts as accelerator watts.
2. Connect the implemented provisioned topology candidate to the trusted restricted database host-observer and Kubernetes readers. Validate on a disposable real cluster, then real enrolled hosts; independently verify route identity and lifecycle. Preserve per-source freshness and unknown sample-time status.
3. Add a distinct vendor adapter for per-GPU power/temperature, including evaluation of MetaX C500 supported telemetry. No assumption of NVML parity. Expose bounded, read-only metrics with coverage and provenance; aggregate only disjoint, verified scopes.
4. Correlate power with inference token goodput and TTFT/TPOT over independently verified intervals before any joules/token calculation. Power budgets and Kueue admission remain separate, gated work; OT write/control is out of scope.

## Phase 2B: read-only liquid-cooling observation and simulation baseline

The same opt-in command accepts a provisioned CDU instead of a chassis:

```sh
go run ./cmd/redfish-observe \
  -endpoint https://cdu.example.invalid -cdu 1 -source cdu-lab-1 \
  -ca /path/to/cdu-ca.pem -username ccp-readonly \
  -password-file /path/to/password -ttl 30s
```

Exactly one of `-chassis` and `-cdu` is required. The CDU reader starts at
`/redfish/v1/ThermalEquipment/CDUs/{CDUID}`, checks the CoolingUnit schema,
ID and equipment type, and follows advertised child links only within that
exact CDU (no redirect, proxy, external traversal, control method, or OEM
fallback). Each response is limited to 64 KiB; the entire poll is bounded by
10 seconds or TTL, whichever is shorter. Connector collections must be
complete, unique and non-paginated (up to 16 members on each side); leak
detector counts are bounded too. If an advertised selected resource fails,
no partial snapshot is returned. Absent optional resources remain unknown.

| Resource | Measured fields / meaning |
|---|---|
| CoolingUnit | Source-reported State, Health and HealthRollup |
| PrimaryCoolantConnectors (FWS) | Separate per-connector supply/return temperatures (°C), temperature difference (°C), supply/return/differential pressures (kPa), flow (L/min), heat removed (kW), connector type |
| SecondaryCoolantConnectors (TCS) | Same physical units, kept distinct from the primary side |
| EnvironmentMetrics | Optional PowerWatts (W) as reported for the CDU, not heat removal |
| LeakDetection | Raw group/device names, detector state and optional, unfollowed source URI; absent state is not leak-free evidence |

Per-resource response SHA-256, schema, URI and poll timestamps plus overall
collection expiry allow evidence correlation. A collection is sequential,
not an atomic device snapshot or sensor timestamp. Signed readings and
explicit zero remain distinct from absent readings. Do not sum FWS and TCS
heat removal: these may be two estimates of the same transfer. No rated
capacity, pressure, valve setting or detection state is converted into an
admission decision, available heat budget or automatic safety assertion.
Pump/valve/filter/reservoir metrics and vendor alarms are not collected yet.
No CDU-to-rack identity binding, Prometheus exporter or persistence is mounted.

Reference: [DMTF CDU mockup](https://redfish.dmtf.org/redfish/mockups/v1/1908).
HTTPS tests use a synthetic subset modeled on its resources; this does not
establish compatibility with a particular CDU or firmware. Validate actual
installed sensor coverage, source identity, sample time, unit calibration and
facility topology. Modbus adapters require the model/firmware-specific
register map including address base, function code, type, byte/word order
and scaling. No OT register writes are authorized.

### CompOpt feasibility gate (2026-12-05)

Use an isolated, trusted checkout of [HPE CompOpt](https://github.com/HewlettPackard/compopt)
at revision `4d9bfdc10d9c4bc42f99339a1913de3f64abe1ed` and a separate Python
environment. Baseline: Python 3.12.16, numpy 2.3.5, gymnasium 1.4.0, pytest 9.2.0.
Install dependencies per the pinned upstream instructions in that environment.
From CCP, with that environment active:

```sh
python scripts/compopt_thermal_smoke.py /path/to/compopt
cd /path/to/compopt
PYTHONPATH="$PWD" python -m pytest -q
PYTHONPATH="$PWD" python examples/05_joint_datacenter.py
```

Observed outcomes:

- Upstream suite: 125 passed and two failed (`TestJointDCDictEnv::test_create`,
  `test_dict_obs`): default observation normalization cannot initialize the
  Dict observation space. The CCP smoke explicitly disables normalization;
  it does not fix or patch upstream.
- Upstream joint heuristic example: 720 steps, simulated maximum hotspot
  184.141 °C, thermal-violation fraction 0.985, mean PUE 1.682, zero jobs
  completed. Execution success is **not** a thermal-safety or efficiency pass.
  The example's use of normalized observations also merits separate review.
- CCP smoke: fixed seed 42, twelve steps, finite observations/rewards,
  simulated maximum hotspot approximately 184.408 °C with the specified
  synthetic actions. This is an interface smoke, not an operating strategy.
- Isolated upstream scheduler comparison: with node temperatures 85/55/70 °C
  and one identical job, FCFS selected node 0, ThermalAware selected node 1.
  The joint environment's scheduler uses RL_AGENT by default and its step
  does not supply per-node temperature to the scheduler; this isolated test
  is not a joint thermal-aware policy evaluation.

Keep CompOpt optional and offline; no production dependency, model
calibration, guaranteed performance, thermal policy or OT actuation is
introduced. Before a shadow scheduler is considered, establish reproducible
raw physical units and task completion in a controlled simulation, compare
identical workload traces under FCFS and thermal-aware policies, evaluate
shared cooling-domain capacity/faults and stale telemetry, then calibrate
against independently measured lab data. ExaDigiT/Sustain-LC, DSX and vendor
Modbus remain follow-on work; actual temperature limits and capacity must
come from the facility owner and verified hardware.

## Phase 2C: cooling-domain observation

Extend the same immutable facility topology revision, not a second inventory:

```text
dc-1 / rack-a / host-a ── domain-a ── CDU A
                              │       │
                              └────── CDU B
dc-1 / rack-b / host-b ── domain-b ── CDU A (shared)
```

`NewFacilityTopology(revision, hostRoutes, cduRoutes)` accepts explicit
operator-provisioned `FacilityCDURoute` values with a facility ID, a complete
list of cooling-domain IDs served by that CDU, and a configured
`CDURedfishReader`. Host-only callers pass nil for CDU routes. A CDU route must
refer to a domain already present in a host route of that facility.
A domain with no configured CDU remains unobserved. Duplicate physical
origin/CDU routes (including a CDU split across two route records), unknown
domain membership, source/origin aliases across host and CDU routes,
duplicate domain IDs and more than 16 CDUs per domain reject the entire
configuration. Distinct CDUs on one management endpoint are permitted.
Reader values and membership lists are copied.

For a trusted, independently authorized facilities consumer,
`ObserveCoolingDomain(ctx, facilityID, coolingDomainID)` reads every
configured CDU of that exact domain once in deterministic source/ID order.
All device readings, including raw fault state and unknown values, are
retained with the topology revision and each CDU's **full** domain membership.
A separate host liveness observation is not required: cooling diagnostics
remain useful when hosts are offline. Domain lookups must never be mounted
as unrestricted tenant APIs. Unknown or uncovered domains issue no network
request. No cached values, partial successful aggregate, or silent omission
of an unavailable configured CDU is returned. The domain poll has a
30-second overall deadline and remaining reads are bounded by the earliest
already-observed source expiry; the returned window expires at the earliest
source expiry. All CDU collection windows must be sequential and valid at
completion.

The result is complete only with respect to the configured routes and
selected Redfish resources, not physical plant coverage, simultaneous sensor
sampling, safe operation or remaining cooling capacity. A shared CDU can
appear in several independently obtained domain observations; never add
its heat removal or power across those domains. The topology is provisioned,
not attested by Redfish equipment labels. Operators must independently verify
wiring, redundancy, shared upstream water/capacity limits and revision
lifecycle. This is unmounted diagnostic evidence only; no scheduler authority,
budget, write path or new persistent registry is introduced.

## Phase 3A/3B: diagnostic per-connector heat projection

`AssessCoolingHeat(domainObservation, profiles, now)` consumes a fresh
`CoolingDomainObservation` from Phase 2C. It performs no additional I/O or
expiry extension. Each configured CDU keeps its identity and all shared
domain memberships, raw device health, separate primary and secondary
connector readings, connector resource URI/schema, response digest and poll
window. Absent groups remain absent. It does **not** total the two sides or
add a shared CDU's power across domains.

The projection preserves the device-reported `HeatRemovedkW` independently
from an optional model estimate. The operator must explicitly supply a
`ConnectorHeatProfile` scoped to topology revision, facility, source, CDU
and connector URI, including a calibration/profile revision, density
(kg/m³), specific heat (J/kg/K), absolute positive uncertainty bounds on
density, specific heat, flow (L/min) and each temperature (°C), and the
applicable temperature range and maximum model flow. There is no default
water property, no inference from a different connector, and no silent
fallback to another profile. Duplicate, unmatched or invalid profiles,
stale observations, malformed sensor values, ambiguous connector ownership
or missing required resource evidence reject the projection.

For an advertised Pair connector with flow and both temperatures within
the entire declared model envelope, estimate:

```text
Q_model [kW] = (flow [L/min] / 60000) * density [kg/m³]
                * specific_heat [J/kg/K] * (return - supply) [K] / 1000
```

This is a single-phase constant-property sensible-heat approximation with
a declared nonnegative forward-flow assumption. Reverse reported flow is
outside the model; zero flow remains zero at the nominal point (lower flow
bound truncated to zero under the assumption). A negative or zero
temperature gradient is retained, not converted to absolute magnitude.
Estimate bounds propagate the supplied absolute input-error intervals:
use both temperature errors in the delta, lower and upper positive fluid
properties and flow, and all four signed product extrema. Nonfinite
arithmetic is unavailable, not zero. These intervals are conditional
engineering bounds, **not** statistical confidence bounds or a guarantee
of total measurement accuracy. Transients, sensor sample skew, coolant
composition drift, phase changes and model bias are not bounded by this
calculation; Redfish poll freshness is still not sensor sample freshness.

A missing profile/reading, non-Pair connector, or out-of-envelope model
input yields an explicit reason and no estimate; device-reported heat
remains independently available when present. The complete matched profile
is retained with the result even when an estimate is not possible. For
synthetic fixture values 42 L/min, 30/40°C, density 1000 kg/m³ and cp 4180
J/kg/K, the nominal model gives 29.26 kW while the device fixture reports
25.48 kW; neither replaces or validates the other.

The report is a pure diagnostic projection of trusted in-process inputs,
not a new authorization or sensor attestation contract. Digest format,
resource schema/path ownership and ordered collection windows are checked;
without retained raw bodies they cannot cryptographically re-verify sensor
values or prove the operator's physical calibration. No sensor-sample time
is inferred, no CDU or domain capacity, redundancy, available headroom or
SLO is asserted, and no OT register, control API or scheduler is mounted.
Before any thermal budget, independently verify wiring, measurement
bounds, operating conditions, validity of each fluid profile, and actual
available cooling capacity with facility owners and lab measurements.

## Phase 3C: Prometheus text exposition (read-only, opt-in)

The existing one-shot command retains JSON by default. For an independently
provisioned CDU use `-format prometheus` (chassis mode still supports JSON only):

```sh
redfish-observe -endpoint https://cdu.example.invalid \
  -cdu 1 -source cdu-lab-1 -ca /path/to/cdu-ca.pem \
  -username ccp-readonly -password-file /path/to/password \
  -ttl 30s -format prometheus
```

This emits one complete Prometheus 0.0.4 gauge frame on stdout, or exits
nonzero on source/validation/write failure. No HTTP listener, background
polling, new runtime dependencies, deployment manifests or normal release
packaging changes are added. A trusted in-process facilities consumer can
instead call `RenderCoolingDomainMetrics(observation, profiles, now)`, which
uses the existing scoped heat projection and raw device read in the same frame.
The CLI does not fabricate a topology or calibration to export derived heat.
The domain function is not wired to a public/tenant API.

### Metric families and units

| Metric suffix after `ccp_cdu_` | Meaning |
|---|---|
| `power_watts` | Reported CDU electrical power |
| `flow_cubic_meters_per_second` | Signed reported flow (L/min divided by 60000) |
| `supply_temperature_celsius`, `return_temperature_celsius`, `differential_temperature_celsius` | Reported temperatures/difference |
| `supply_pressure_pascals`, `return_pressure_pascals`, `differential_pressure_pascals` | Reported pressure/difference (kPa multiplied by 1000) |
| `reported_heat_watts` | Device-reported heat removal (kW multiplied by 1000) |
| `modeled_heat_watts`, `modeled_heat_lower_watts`, `modeled_heat_upper_watts` | Signed diagnostic estimate and conditional input-error interval, domain path only |
| `heat_model_available`, `heat_model_unavailable_info` | Estimate presence and bounded reason, domain path only |
| `health_info`, `health_rollup_info`, `state_info` | One reported state with value 1; absent/unrecognized state becomes `unknown` |
| `connector_group_present`, `connector_info` | Presence of selected reported resources |
| `leak_detection_present`, `leak_detector_list_present`, `leak_detector_count` | Resource/list presence and counts of reported detector states; not leak-free or hazard detection proof |
| `collection_finished_timestamp_seconds`, `export_expires_timestamp_seconds` | Local poll completion and strict expiry; never sensor sample time |
| `cooling_domain_info` | Provisioned facility/domain membership, domain path only |

Physical numeric labels are `source_id,cdu_id` with `side,connector_id`
where relevant. State and reason labels are bounded categories. Full raw
state strings, URI, response digest, detector names, profile revision and
topology revision stay in diagnostic data, not time-series labels. Optional
missing values emit no numeric sample; explicit zero remains zero. Unknown
leak lists do not emit zero counts. Counts are limited to reported entries
classified as OK/Warning/Critical/unknown, not a complete detector inventory.
All metrics are gauges; none are limits, available capacity or energy counters.
Fractions and timestamps are not derived from an assumed sensor sampling rate.

Each CDU is emitted once per successful domain frame; its shared memberships
are distinct info series. Do not collect overlapping domain frames, or raw
and domain frames for the same CDU, as independent physical observations.
Choose a single collection owner per physical CDU. Do not sum primary and
secondary heat or use membership joins to duplicate heat/power across domains.
The full series frame is deterministic, rejects duplicate labelsets,
nonfinite readings or unit-conversion overflow. Format validity was also
checked locally by the Prometheus Python client text parser 0.22.1 on raw
and modeled HTTPS fixture frames.

### Example textfile collector integration

For a restricted existing **node_exporter textfile collector**, choose one
dedicated, operator-owned path per physical CDU. Run the command at an
operator-chosen interval compatible with the bounded poll deadline and TTL.
Publish by atomic rename within the same filesystem only on success;
never redirect directly into the live .prom file. For example (paths and
endpoint are placeholders):

```sh
dir=/path/to/approved/textfile-directory
target="$dir/ccp_cdu_lab_1.prom"
tmp=$(mktemp "$dir/.ccp-cdu.XXXXXX") || exit 1
trap 'rm -f "$tmp"' EXIT
if redfish-observe -endpoint https://cdu.example.invalid -cdu 1 \
     -source cdu-lab-1 -ca /path/to/cdu-ca.pem -username ccp-readonly \
     -password-file /path/to/password -ttl 30s -format prometheus > "$tmp"; then
  # Set permissions for your restricted textfile collector, before publication.
  mv -f "$tmp" "$target"
else
  # Remove only this dedicated stale frame (not other collectors' files).
  rm -f "$target"
  exit 1
fi
```

Even if a process dies and an old file survives, scrape time cannot renew
the underlying observation. For any numeric or status use, gate by the
export expiry at query time, using scrape target labels plus physical ID:

```promql
ccp_cdu_reported_heat_watts
and on (job, instance, source_id, cdu_id)
(ccp_cdu_export_expires_timestamp_seconds > time())
```

The domain path applies the earliest source expiry to every CDU frame.
Missing/expired metrics must be treated as unknown, never as zero load or
healthy state. Clock synchronization and restricted scrape access remain
operator obligations. The one-shot CLI and fixture parser checks do not
constitute verification against a deployed node_exporter, Prometheus
server, real CDU or thermal admission system.

Format and naming references:
[Prometheus exposition formats](https://prometheus.io/docs/instrumenting/exposition_formats/)
and [metric and label naming](https://prometheus.io/docs/practices/naming/).

## Phase 4A: declared thermal budget assessment (advisory only)

`FacilityTopology.AssessThermalBudget` evaluates a proposed batch placement
against independently authorized, operator-declared thermal constraints.
It does **not** calculate capacity from reported heat, nameplate capacity,
coolant flow, calculated exchange power, or GPU utilization.

- Supply a single consistent facility budget revision with authority/evidence
  IDs and a validity window. Each envelope (integer watts) must have already
  excluded non-managed/base heat load and incorporated safety margins,
  redundancy, operating conditions and any additional upstream restrictions.
  Committed watts must include all existing managed loads and outstanding
  reservations against that envelope; neither omit nor double count load.
- Supply an independently validated incremental upper bound (integer watts)
  per exact existing HostIdentity scope, once per host, with its own
  authority/evidence IDs, revision and validity window. Both declarations
  must refer to the same facility and immutable topology revision. IDs are
  correlation metadata, not authentication or proof of the asserted values.
- Require individual constraints for the facility, every candidate host's
  cooling domains and every provisioned CDU serving those domains. Charge
  each host's entire upper bound to each associated constraint; deduplicate
  a CDU by its provisioned source/resource pair per host. Never add capacities
  across domains or divide load among CDUs without validated physical evidence.
  This conservative accounting can reject otherwise feasible placements.
- Compare aggregated demand to `max(0, envelope - committed)` independently
  for each constraint. For example, two 8 kW candidates sharing a CDU with
  12 kW declared remaining capacity each fit alone but exceed the shared
  constraint together (16 kW). An existing overcommit leaves zero remaining
  budget. A zero envelope is an explicit limit, not missing data.
- Unknown/mismatched topology, missing or duplicate limits, duplicate host,
  invalid values, overflow, and expired/future evidence return `UNPROVEN`
  with no partial assessment. A valid complete batch returns
  `WITHIN_DECLARED_BUDGET` or `EXCEEDS_DECLARED_BUDGET`, deterministic
  per-constraint arithmetic, both evidence identities and the earlier expiry.
  All outcomes have `Admitted=false`. Unused known constraints may be present,
  but do not grant any capacity to candidate hosts.

This is an offline reference evaluator: no reads from devices, writes,
scheduler extension, durable reservation, allocation, or facility control.
It assumes topology wiring, common clocks, truthful commitments, physically
validated envelopes and demand upper bounds; the observer cannot establish
those assumptions. In particular, unmodeled shared upstream equipment and
transient constraints must be covered by independently validated derating,
not by asserting that topology coverage proves cooling safety.

Two independent assessments using one snapshot may both return
`WITHIN_DECLARED_BUDGET`. They do not hold budget. Before wiring this into
Kueue or scheduler admission, the existing Provider/Pool/Workload/Allocation
authority must validate the declarations, bind them to live allocation
identity and implement durable atomic reservation/release across shared
constraints, revision fencing and expiry/reconciliation. Do not create a
second independent allocation authority or use an assessment as a grant.
No real CDU capacity, workload heat model or concurrent reservation has
been validated here.

## Phase 4B1: signed declarations and pending Allocation binding

The unsigned Phase 4A evaluator remains available for engineering experiments.
Do not use it for admission. The new in-process
`FacilityTopology.AssessSignedThermalBudget` additionally checks:

1. Independently provisioned Ed25519 facility-budget and workload-demand
   policies, with distinct authority IDs, key IDs and public keys. The
   trusted caller supplies the current facility, topology, budget and demand
   revisions and exact current Allocation identity; claims cannot choose the
   keys or revisions. No key provisioning, rotation or revocation registry
   is implemented here.
2. The versioned signature payloads are constructed by
   `ThermalBudgetSigningBytes` / `ThermalDemandSigningBytes`: respective
   ASCII domain prefixes `ccp/thermal-budget/v1` and
   `ccp/thermal-demand/v1` followed by NUL and the Go struct JSON, with
   UTC RFC3339Nano timestamps and ordered arrays. The candidate contract
   restricts all identities to the existing bounded ASCII route-ID format.
   Preserve array order; the demand includes `sha256:` plus the lowercase
   hex SHA-256 of the **entire** budget signing payload (domain included).
   Altering limits, commitments, host demand, identity, times or revisions
   invalidates the corresponding signature or hash join. This is a v1
   Go-to-Go signing contract, not a general canonical JSON wire protocol.
3. `Repository.ReadThermalAllocationCandidate` reads the existing tenant
   Workload/Allocation/Operation snapshot. Exactly the current ACTIVE,
   ACCEPTED Workload, latest PENDING Allocation and pristine PENDING CREATE
   (version 1, fence 0, no observed resource/cleanup) are required, with no
   ambiguous current-generation rows or truncated history. Demand signs
   tenant/project/workload/allocation/provider/pool, generation, Workload
   and Allocation versions, CREATE identity/version and both request digests.
   Every demanded host must belong to the same tenant/provider and its exact
   provisioned topology. Actual pool membership, physical host assignment,
   Project authorization and trusted SQL connection/search_path are still
   independently verified caller obligations.
4. Independent signer windows, positive maximum evidence age (at most one
   hour), and declaration validity windows constrain the result to the
   earliest expiry. A verified result preserves the exact signed payload
   digests and allocation binding. It exposes a copied constraint projection
   and time-only freshness, never a grant; unverified input returns no usable
   result. Both fit and exceeds remain advisory.

The repository test exercises existing acceptance and lease transitions,
with a real PostgreSQL requirement in the existing Go workflow. In
particular, a claimed CREATE must no longer resolve as a pristine candidate.
These reads are not synchronized with facility policy, provider placement
or later writes. A valid signature proves possession of the corresponding
configured private key, not physical truth, key non-revocation, monotonic
revision currency or authority provisioning. An old caller policy can
accept an old signed claim; there is no durable replay ledger here.

**Do not reserve by calling this after acceptance.** The existing
`AcceptWorkload` commits a dispatchable operation and outbox event, so a
subsequent advisory read can race dispatch. Thermal-enabled acceptance (or
the existing dispatch boundary, with a proven gate before side effects)
must validate the current declaration/key/revision and exact existing
allocation lineage under lock, serialize shared facility constraints across
tenants, and atomically persist the budget charge with the authoritative
operation. Committed watts must not count the same reservation twice when
a new facility snapshot arrives. A hold cannot expire into free capacity
merely because the declaration expires; release requires the existing
recovery/absence proof. No new tables, roles, mutation APIs or scheduler
hooks are introduced in this increment.

## Phase 4B2: transactionally recorded thermal shadow holds (candidate only)

The opt-in `migrations/candidates/thermal_shadow_reservation.sql` schema and
`Repository.ReserveThermalShadowCandidate` are a **disconnected disposable
database experiment**. The numbered production migration runner does not
install these tables. No API, scheduler, outbox dispatch or worker calls
the method. Do not apply the candidate DDL to a production database.

- Independently provision exactly one frozen, facility-global budget pin:
  facility ID, topology revision, budget revision, complete signed budget
  SHA-256, and expiry. No aliasing of the same physical plant under different
  facility IDs is allowed. This is an administrator/fixture-installed pin,
  not a key provisioning or revision rollover service. Its base commitments
  exclude the simulated shadow holds, so each is counted exactly once.
- Accept only a verified signed advisory result. The writer is a trusted
  internal experiment; the caller must still obtain current independently
  authorized signer policies, key revocation status, topology, placement and
  Project scope. This candidate is not a restricted-writer security boundary.
- A READ COMMITTED transaction locks the facility row, then the exact existing
  CREATE, Workload and Allocation rows (operation-before-workload order).
  Recheck the active accepted generation, pristine CREATE, identities,
  request digests and versions. Check there is exactly one current-generation
  operation. Recheck freshness with the database clock after lock waits and
  after writes; round evidence expiry down to PostgreSQL microseconds.
- Sum existing positive shadow charges independently for every constraint,
  using PostgreSQL numeric sum of BIGINT watts. Compare against signed
  remaining watts less the new demand before inserting any rows. The
  facility lock serializes cooperating writers across tenants/providers,
  including different cooling domains that share a CDU. Atomically insert
  one allocation-linked record and all its normalized scope charges.
  No partial hold on denial or rollback.
- Same Allocation and identical signed budget/demand digests replay without
  extending the stored window or charging again, only if still fresh and
  current. Changed intent conflicts. A different facility cannot create
  another hold for the same Allocation. SQL foreign keys and uniqueness
  bind records to existing allocation/operation identities and the pinned
  budget. A revision replacement while holds reference the pin is blocked.
- **Count all shadow charges even after evidence expires**. Expiry, lease
  transitions, ambiguous commits and failures never prove physical absence.
  There is intentionally no release, renewal, rollover or automatic
  reconciliation yet. A disconnected shadow experiment may become full;
  this is preferable to inventing safe capacity. Direct privileged DML is
  outside this cooperative experiment, and the schema has no runtime grants.

A dedicated step in the existing Go workflow installs candidate DDL only in
the disposable CI database and requires the real PostgreSQL test (no skip).
The test uses actual CCP acceptance/lease transitions and signed synthetic
demands, with separate tenants and cooling domains sharing a CDU at 12 kW
remaining. It exercises competing 8 kW transactions, exact replay,
changed intent, rollback, expiry while waiting for a lock, a final 4 kW
charge, retained expired charges, and rejection of a replaced budget pin.
All hardware and budget values are fixtures.

The existing acceptance path already emits dispatchable CREATE operations;
locking this candidate later does **not** block that path or grant a dispatch
permit. Production integration requires a separately provisioned authority
and an atomic gate at the existing acceptance/dispatch boundary, with
transactional budget-version reconciliation and verified allocation release.
No scheduling or industrial device operation is authorized by a shadow hold.

## Phase 4B3A: release-preflight history and recovery projection

The existing isolated shadow candidate schema now preserves per-device
release-preflight history. This is **not a thermal capacity refund**.
A signed DRA Unprepare assertion covers a particular Claim/Pod/device epoch;
one assertion (or a count of assertions) cannot establish whole-workload
heat absence, complete host/device coverage, real driver RPC execution or an
authoritative Allocation RELEASED transition.

- `InspectThermalShadowHold` reads the exact tenant/project/workload/
  allocation/provider/pool/facility binding and reports the original budget
  and demand digests, evidence expiry, current Workload/Allocation/CREATE
  phases, and count of historically recorded per-device preflights.
  `Held` remains true even when a declaration is expired, a source has been
  revoked, or the current phase changes. This is a read projection, not an
  authorization decision or a live count of still-valid release receipts.
- `RecordThermalShadowReleasePreflight` takes the same facility lock as
  the reservation writer, then verifies exact historical CREATE and current
  releasing Allocation/Workload/DELETE with `ValidateRecordedReleaseSameTx`.
  It reuses the registered-source lock, immutable signed DRA journal, existing
  generation fences and exact scope validation. It additionally checks the
  actual durable historical CREATE and reconciled DELETE absence observation
  and its existing outbox link against the supplied candidate. A successful
  DELETE status without matching persisted observation is insufficient.
- Timestamp checks use PostgreSQL's actual time, including a fresh statement
  **after** acquiring the registered-source lock and after insertion/replay.
  The second check detects a revocation committed just before a lock wait.
  Source and current authoritative row locks are held through the candidate
  transaction. No caller-selected historical time can legitimize an expired
  source. Still no independent collector/driver transport attestation claim.
- Append one record keyed by the immutable DRA journal's cluster/source/event
  identity, with exact reservation/facility, current DELETE and row-version
  fence, absence observation ID and journal record digest. FK constraints
  pin the records to their source rows. Exact current evidence replay returns
  no new row and does not extend timestamps. A changed fence is a conflict;
  expired/revoked evidence is denied even on replay. Historical records
  remain available for diagnosis. Candidate reservations, charges and
  preflights have UPDATE/DELETE/TRUNCATE rejection triggers. Privileged DDL
  ownership remains outside this cooperative experiment.
- Keep every charge. The accounting query deliberately never consults the
  preflight journal. Do not reclaim on evidence timeout, DELETE success,
  preflight success or a terminal phase label. There is no release/rollover
  method, production grant, scheduler gate or numbered migration.

The existing mandatory disposable PostgreSQL shadow test now extends the
actual expired hold through a fixture-only historical CREATE/releasing state,
the existing DELETE lease/reconciliation APIs and the restricted DRA journal
writer. It requires matching durable absence, rollback and exact replay,
version/revocation denial, immutable history and inspection by a reconstructed
Repository; the full shared CDU 12 kW stays charged, so even a 1 W subsequent
candidate is still rejected. This is a repository reconstruction check,
not a PostgreSQL process-restart or real hardware test.

Next gate: establish the trusted *whole Allocation* release decision and
coverage across all charged hosts/devices (including non-DRA and multi-host
workloads), independent physical/placement/collector corroboration, and
a transactionally durable terminal authority. Only then design a single
append-only release accounting transition and reconcile a new signed facility
budget revision with existing commitments. Do not derive refund authority
from this preflight journal.

## Phase 4B3B.1: exact historical Claim device coverage

The next isolated preflight can validate the complete device set of **one**
historical DRA Claim, not a complete Allocation. The existing binding store
supports a single generated Claim, direct non-shared device request and a
single placed Pod; its immutable snapshot cannot establish that every
physical GPU/host charged by the thermal demand belongs to this Claim.
No authoritative Allocation terminal transition is implemented here.

- `ReadPinnedPreDeleteDRASnapshotSameTx` reads the existing immutable
  PostgreSQL snapshot and CREATE pin in the caller's transaction, verifies
  the canonical digest and exact CREATE/DELETE request lineage, and refuses a
  missing or different pin. No caller-supplied reduced device list may define
  the expected set. The underlying snapshot has structural provenance only.
- `RecordThermalShadowClaimCoverage` requires a bounded batch of exactly
  one independently signed, recorded receipt per device in the stored
  Claim epoch (same cluster, Pod, Node, Claim UID/resourceVersion,
  snapshot and CREATE/DELETE identifiers). Reject omissions, duplicates,
  extra devices and inconsistent Kueue/Pod/Claim absence views; the source
  registry and exact journal correlation are still required for each event.
  The caller must independently authorize the scope and source/cluster
  identity; the snapshot itself does not pin a cluster or authenticate a driver.
- Use one READ COMMITTED transaction and the existing per-device preflight
  writer, with source locks acquired in deterministic source/key order. Each
  operation, scope and durable absence is independently matched under the
  existing reservation/operation fences. Revalidate every source and
  receipt at the live database clock after all appends and lock waits. Any
  error rolls back all new preflights; already committed history remains.
  Replay of the complete still-current set appends zero records; there is
  no renewal. Version changes and source revocation deny replay.
- The return count is the number of new **per-device history rows**, not
  release authority. There is no separate claim-completion authority/table,
  no reinterpretation of a historical preflight count as current coverage,
  and no change to the shadow accounting sum. All facility/domain/CDU
  charges remain held even if the full pinned Claim batch validates.

The mandatory disposable PostgreSQL acceptance now uses two fixture devices
in a persisted pre-delete binding snapshot, real restricted journal writes
and durable DELETE absence. It requires missing/duplicate/foreign or
inconsistent evidence denial, forged smaller manifest denial, no partial
append when the second receipt is missing, exact replay in reverse order,
version/revocation denial, and unchanged shared CDU charges. A completed
run demonstrates transaction and identity invariants, not actual driver
execution or physical cooling safety.

Remaining gates: trusted complete Placement/Allocation device and host
manifest (including multi-Pod, multi-Claim and non-DRA workloads), binding
of that manifest to the charged thermal demand/topology, independently
authenticated physical deallocation and authoritative terminal lifecycle
evidence. A whole-Allocation refund and budget revision rollover remain
blocked until these are established. No production schema, API, or OT
control is introduced.

## Phase 4B3B.2a: immutable declared host placement and charge provenance

The previous candidate persisted only an aggregate constraint sum. That
made it impossible to recover which hosts were declared, how each host was
charged, or distinguish an equal aggregate produced by a different rack
route. The next candidate preserves exact host provenance without changing
the existing capacity accounting or lifecycle authority.

- Thermal assessment derives deterministic `HostCharges` from the **same**
  constraint loop used for aggregate arithmetic: independent HostIdentity
  scope (tenant/provider/host/cluster/Node UID), provisioned rack, exact
  facility/cooling-domain/CDU key and full host upper-bound watts. The shared
  CDU scope is still counted once per host even across overlapping domains.
  Watts repeated across different constraint scopes are not additive energy.
- The verified assessment copies the signed demand bytes/signature and host
  contribution projection; callers cannot mutate the receipt via accessors.
  The isolated candidate reservation persists the exact domain-separated
  demand bytes, original signature and host contribution array in its existing
  immutable row, atomically with aggregate charges. PostgreSQL checks the
  payload SHA-256 and signature length; the original signature was checked
  by the verified assessment, not by SQL. No endpoint credentials are stored.
- Exact replay must match original demand bytes, signature, complete
  host-to-constraint projection and aggregate charges. Even a same-revision
  rack drift with identical aggregate watts conflicts. An independently
  authorized topology remains mandatory: v1 signs the topology **revision**,
  not a canonical digest of the topology content. This does not prevent
  an operator from misprovisioning new allocations under the same revision.
- The existing scoped hold-inspection query loads original placement and
  aggregate charges in one statement. It checks the canonical payload and
  digest, exact allocation scope, facility/revision and budget digest, the
  complete declared host set and per-host watts, unique constraint scopes,
  consistent racks, mandatory facility/domain/CDU coverage and exact aggregate
  sums with overflow checks. Historical inspection does not reauthenticate
  signer trust or query live topology. An inconsistent/missing projection
  yields an error, never an availability or release decision. Every hold,
  including expired holds and full Claim preflights, remains charged.
- Candidate schema only: no numbered migration or upgrade of deployed
  schema, no new writer role, admission path, scheduler, or OT writes.

The mandatory disposable PostgreSQL test now reserves two declared hosts in
different racks per successful hold. Two competing 8 kW allocations still
share 12 kW CDU capacity (one winner, exact 4 kW remainder); the test requires
atomic rollback, six host contributions per successful hold, exact recovery
and changed rack replay rejection. Expired evidence and Claim preflight must
not alter the original host projection or return capacity. Fixtures represent
declared placement, not physical hardware allocation.

Next gate: independently authenticated, whole-Allocation actual device /
Pod / Claim / host inventory covering the persisted demand manifest, including
non-DRA workloads. Actual placement may differ from the signed proposal:
neither the proposal nor its conserved charge sum proves the entire Allocation
was released. Whole-Allocation terminal authority, physical deallocation,
reconciliation and refunds are still held.

## Phase 4A-power: joint declared electrical and cooling budget

The same immutable FacilityTopology now supports an independent electrical
budget projection before any production capacity ledger or admission effect.
The tests use synthetic operator declarations, not a power meter, BMC rating,
PDU/UPS register map, or physical GPU workload.

- `AssessPowerBudget` accepts explicitly declared, current, facility-local
  electrical envelopes and same-snapshot managed commitments in integer watts.
  Each host's incremental upper bound is independently supplied and charged
  once to the facility, its rack, and every provisioned power domain (including
  upstream shared constraints and redundant feeds). Rack and domain IDs are
  distinct scope kinds; another facility cannot supply a matching domain by
  name. Physical load sharing, line/phase limits and N+1 derating are not
  inferred; provisioning must enumerate all required domains and declare
  conservative envelopes.
- Headroom is `max(0, envelope - committed)`, where commitments must include
  accepted-but-not-yet-started and active managed demand exactly once. Invalid,
  missing, foreign, duplicate, expired, future or overflowing declarations
  return UNPROVEN with no partial constraints. Explicit zero headroom is a
  valid closed envelope, not missing data. Scope charges are explanatory and
  must not be summed across different levels as total power.
- Example: two 7.5 kW demands each fit a shared 12 kW feed in isolation, but
  together require 15 kW and exceed the declared headroom by 3 kW. The same
  two hosts can independently declare 16 kW of incremental heat. A joint
  assessment checks both dimensions, never adds electrical watts and thermal
  watts, and retains separate constraint results and provenance.
- `AssessFacilityBudget` requires the exact same declared host set, topology,
  facility and demand/placement revision for both assessments. It returns
  WITHIN_DECLARED_BUDGET only when both dimensions fit, EXCEEDS_DECLARED_BUDGET
  if either exceeds, or UNPROVEN on a missing/unproven/mismatched dimension;
  expiry is the earlier of both assessment expiries. Every result has
  `Admitted=false`. Shared revision strings correlate caller declarations;
  they are not authenticated allocation identity. Electrical evidence is not
  signed or independently verified by this arithmetic. The existing signed
  thermal reservation and release contracts are unchanged.

This is an unmounted, read-only candidate. It is not a reservation, a verified
facility capacity signal, Kueue AdmissionCheck, phase/current or hydraulic
safety proof, or authorization to write power/cooling equipment. A later
candidate must independently authenticate power budgets and workload bounds,
pin topology content and existing Allocation identity, integrate both
constraint sets in one facility-serialized durable reservation transaction
before dispatch, and retain holds until independently proven release.

### Joint signed evidence (candidate, not admission)

`AssessSignedFacilityBudget` verifies four domain-separated v1 Ed25519
declarations in one evaluation using independently provided current policies.
The existing thermal v1 signature format is unchanged.

- The electrical budget signs a facility-local topology content digest
  (`BudgetTopologyDigest`) covering the revision, exact HostIdentity scopes,
  racks, canonical electrical/cooling domain membership, and configured
  BMC/CDU source, resource and canonical origin identities. Shared CDUs are
  represented once. Ordering is deterministic. Credentials, TLS clients and
  sensor data are excluded. Reusing a revision with different route content
  no longer passes against an unchanged independently provisioned digest.
  This is a pin of operator declarations, not hardware or wiring attestation.
- The electrical demand signs the exact electrical budget payload SHA-256,
  both exact cooling payload SHA-256 values and the existing independently
  read `ThermalAllocationBinding` (Workload/Allocation/CREATE request digests,
  generation and current pristine pending CREATE versions). A different but
  validly signed thermal snapshot cannot be composed with a stale electrical
  claim. Both demand declarations must still name the exact same host set,
  facility, topology revision and placement revision.
- Facility budget authorities are separated from demand authorities across
  both dimensions (authority ID, key ID and public key). Independent policy
  pins, authority/key validity and bounded evidence age are checked at one
  assessment time; the joint expiry is the earliest electrical or cooling
  expiry. Inputs, returned constraints and retained exact electrical
  payload/signature accessors cannot mutate the verified receipt.
- No result is returned on missing/expired or contradictory claims. Fitting
  budgets remain advisory with `Admitted=false`; exceeded budgets retain
  both independent signed constraint assessments. Passing signatures do not
  prove source calibration or physical capacity, and the in-process receipt
  is not a key revocation service or durable current allocation fence.

Acceptance uses synthetic facility/workload declarations and real Ed25519
keys/signature verification. No real PDU/CDU/GPU measurement is implied.
The next required step is to bind this receipt and topology/budget digests
into the existing facility-serialized shadow transaction, atomically persist
both charge sets on the current CREATE fence, retain on expiry/ambiguous
release, and prove competing reservations on PostgreSQL before an
AdmissionCheck candidate. No database schema, production grants, endpoint,
scheduler integration or equipment control is added by this increment.

## Joint electrical/cooling shadow candidate: one atomic facility hold

The existing opt-in thermal candidate schema can now be provisioned in
**joint mode**. `ReserveFacilityShadowCandidate` uses the same facility row,
Allocation/CREATE fence, thermal reservation identity and normalized cooling
charges; it adds signed electrical evidence and independent electrical scope
charges in the same READ COMMITTED transaction. This is not a second
reservation authority. Thermal-only facilities retain their existing candidate
path. Facility pins are immutable; choose the mode at initial fixture
provisioning, not by converting an existing hold or changing a budget.

- A joint-mode pin includes the complete topology-content SHA-256, exact
  cooling and electrical budget revision/digests, and both expiries.
  Independently authorized base commitments must exclude all shadow holds.
  Both budget and demand signatures were previously checked by the
  immutable verified receipt; no tenant-provided charge rows are accepted.
- The facility mutex serializes all writers before checking the existing
  CREATE/Workload/Allocation fence. The thermal-only writer fails closed on
  a joint pin; a deferred constraint trigger additionally prevents
  committing a thermal-only reservation or an incomplete electrical charge
  manifest in joint mode. The same deferred check conserves cooling scope
  totals in both modes, and fires on charge inserts as well as reservation
  inserts to reject surplus rows appended after a hold commits. Missing paired
  historical evidence is rejected, not interpreted as extra capacity.
- Aggregate each dimension independently: facility/rack/all feed constraints
  for electrical watts, facility/cooling domain/CDU for thermal watts.
  Use numeric sums of bigint charges; a single violated constraint denies
  the entire transaction. The two dimensions are not physically additive.
- Store exactly one allocation hold and the electrical budget/demand signed
  bytes, signatures, digests, host charge manifest and normalized charges.
  Replays must match both sets and every normalized charge. The stored hold
  expires at the earliest receipt/pin deadline, rounded down. Check the DB
  clock after lock waits and writes. Expiry never removes either charge.
- The disposable PostgreSQL gate exercises real signed synthetic claims,
  two independent cross-tenant bottlenecks (shared feed and CDU), denial in
  either dimension, rollback and injected power-write failure, lock-wait
  expiry of just the electrical demand, exact replay, changed intent,
  current CREATE fencing, historical charge integrity and thermal bypass
  denial. The candidate is not a physical capacity measurement.

No production numbered migration, runtime grant, endpoint, provider
dispatch permission, budget rollover/refund, scheduler modification or OT
control is introduced. A joint hold is still a disconnected shadow candidate,
not a safe-to-run assertion. Current signer revocation and physical wiring,
equipment limits and cooling performance need independent validation.

### Joint hold recovery projection (read-only)

`InspectFacilityShadowHold` reads the exact tenant/project/workload/allocation,
provider/pool and facility scope in one PostgreSQL statement snapshot. It joins
the existing thermal hold, immutable joint evidence, both frozen pins, and
authoritative Allocation/CREATE generation. It returns no partial projection
for missing or inconsistent evidence, including a thermal-only hold.

The historical check verifies canonical domain-separated bytes/digests, the
original reservation binding and cross-dimension demand linkage, exact host
set and matching rack declarations, positive facility/rack/feed contributions,
all normalized scope totals and signed electrical limit membership. Historical
recording and expiry must remain bounded by stored pins and signed windows.
Normalized output charges are explicitly held watts, not remaining capacity.
The current workload generation/version, allocation version, CREATE status and
version, desired state, latest allocation and expiry are diagnostic only.
Lifecycle advancement or expiry never releases either hold. The inspection
does not prove a pristine CREATE fence, refresh signatures or mutate rows.

The full historical topology manifest, historical signer keys and cooling
budget payload are not persisted by this candidate. The stored topology
digest and cooling budget digest are checked against their exact pins; this
cannot reconstruct physical routing, detect every coherent privileged rewrite
of the route declarations, or reverify signature authenticity/current trust.
The caller still independently authorizes all scope access. No cross-tenant
facility balance endpoint, release, rollover, scheduling or OT control exists.

The mandatory disposable PostgreSQL test includes cross-scope denials,
expired and advanced-lifecycle readback, rollback-only owner fault injection
against stored power/cooling rows and lineage, and checks that reservations
and both charge sets remain unchanged. Separate commit-time regression tests
reject late extra electrical and cooling rows (including legacy cooling-only
holds) with SQLSTATE 23514 and verify historical readback remains intact.
No unproven partial result is exposed.

### Pre-CREATE advisory decision (no capacity write)

`EvaluateFacilityShadowCandidate` uses the same verified joint receipt,
facility row mutex, exact current Allocation/CREATE fence, frozen budget
pins, expiry checks and independent accumulated charge checks as the
reservation candidate. It runs in an ordinary transaction to allow row
locks, stops before any INSERT, and rolls back to release the locks.
No new table, persisted decision journal, grant or mounted API is involved.

- **PASS / DECLARATION_AND_LEDGER_FIT:** the demand could fit at the checked
  instant. No capacity is held by this call. Independently passing
  evaluations can compete for the same headroom.
- **PASS / EXACT_EXISTING_HOLD:** the current request matches an already
  recorded joint hold, including normalized charges and its expiry.
- **DENY:** a declared electrical, cooling or both-dimensions bound fails,
  or a shared electrical/cooling constraint fails when existing holds
  (including expired holds) are counted. Shared constraint evaluation stops
  at the first proven failure. A denial is not a complete constraint report.
- **UNKNOWN:** missing, stale, mismatched or conflicting evidence, an
  advanced CREATE, cancellation or a storage failure. No partially verified
  binding, digest, timestamp or shared balance is returned.

PASS/DENY bind the exact allocation, signed evidence digests, facility,
database evaluation time and earliest applicable expiry. The result is
point-in-time, not evidence of remaining capacity, physical GPU assignment,
current signer trust, or authority to start a workload. A later reservation
must independently recheck and atomically commit. Tests prohibit even
rolled-back ledger DML with table locks and exercise real lock-wait expiry.

This is a **pre-CREATE** decision. Do not translate it into Kueue
AdmissionCheck Ready/Rejected: Kueue quota and AdmissionCheck status are
observed after the Job exists, whereas this ledger checks an unexecuted
CREATE. Correlation to exact durable Job/Workload UIDs and a separately
authorized policy for that later lifecycle boundary remain prerequisites.
