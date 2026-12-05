# Energy & Thermal-aware infrastructure: Redfish observation (Phase 1)

**Status:** experimental source-build CLI and unmounted read-only adapter. Not production hardware validation, a facility controller, a Console API, or a scheduling/cost authority. This work is independent of the v0.1/v0.2 release candidates.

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

## Verification and subsequent work

```sh
GOTOOLCHAIN=local go test -race -count=1 ./internal/observation ./cmd/redfish-observe
GOTOOLCHAIN=local go vet ./internal/observation ./cmd/redfish-observe
```

Tests drive the adapter and CLI through a real local HTTPS server with synthetic Redfish responses: exact resource, explicit zero, optional readings, checksum, freshness and scope, malformed data, untrusted TLS, authentication/authorization failure, non-success status, no redirect, oversized response, cancellation, and required credential files. A green test does not prove a physical BMC or GPU supports the contract.

Next acceptance gates, in order:

1. Verify the read-only route and supported schema/units on real lab BMCs. Record firmware versions and independently compare the BMC power with a meter/PDU. Do not treat total chassis watts as accelerator watts.
2. Bind Redfish chassis to an enrolled Provider-scoped HostIdentity, then to rack/power/cooling domains using independently provisioned topology. Reject ambiguous mappings. Preserve per-source freshness and unknown sample-time status.
3. Add a distinct vendor adapter for per-GPU power/temperature, including evaluation of MetaX C500 supported telemetry. No assumption of NVML parity. Expose bounded, read-only metrics with coverage and provenance; aggregate only disjoint, verified scopes.
4. Correlate power with inference token goodput and TTFT/TPOT over independently verified intervals before any joules/token calculation. Power budgets and Kueue admission remain separate, gated work; OT write/control is out of scope.
