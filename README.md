# Compute Control Panel

**Inspect Kubernetes compute and accelerator observations in a read-only control console, with evidence and uncertainty clearly separated.**

异构算力基础设施控制台：快速查看集群、节点和 GPU 扩展资源上报，核对来源、时效及异常状态。当前为开发预览，不等同生产设备监控或调度许可。

| Try today / 当前可体验 | What the experience proves / 边界 |
| --- | --- |
| Local Demo | Three read-only screens with explicitly synthetic observations; no cluster or credentials needed. |
| React Console preview | Resource overview, cluster and GPU report search, filtering, evidence; Demo and authenticated loopback Live modes. |
| Live Console | Scoped Kubernetes Node reads over HTTPS with verified session and logout; see the [Live Quickstart](docs/product/LIVE-CONSOLE-LOCAL-QUICKSTART.md). |
| Native development bundle | Exact source-bound binaries, migration files and checksum; see the [bundle guide](docs/operations/CANDIDATE-BUNDLE.md). |

**Not yet a production GPU product:** reported capacity is not physical inventory, utilization, idle capacity, confirmed deallocation, or billable usage. A development preview is not a signed release.

## Install with an AI Coding Agent / 一句话安装

Copy this instruction into Codex or another coding agent:

> Install the verified local CCP React Demo from `https://github.com/avaargsh/compute-control-panel`, following the CCP use skill. Pin a trusted revision or archive, check the environment, start the isolated loopback instance, verify the synthetic results, and report the actual version, URL, evidence and stop method. Do not modify cluster permissions or unrelated processes.

[CCP use skill](skills/ccp/SKILL.md) · [Agent quickstart](docs/operations/AGENT-QUICKSTART.md) · [Troubleshooting](docs/operations/TROUBLESHOOTING.md)

### No GitHub download account? / 无需下载账户

The durable installation path is a fresh checkout of the independently tested
public source (Go 1.27.5, Node 22, npm, make, Git, Bash and Python 3 are
required; network access is needed for dependency downloads):

```bash
git clone https://github.com/avaargsh/compute-control-panel.git
cd compute-control-panel
git checkout --detach d9c1319465f08825bfaea8cf9dc2cd5160542344
python3 -B scripts/react-first-run.py --expect-source d9c1319465f08825bfaea8cf9dc2cd5160542344
```

For another independently reviewed revision, pin its full commit SHA in both
commands, not an arbitrary or moving branch name. The command checks the revision and
preflight, installs lockfile dependencies, builds the React preview, starts
an isolated OS-assigned loopback instance, verifies the synthetic business
scenario and stops that instance. It emits a single JSON receipt; build logs
go to stderr. On success the receipt includes the explicit command to start
the installed preview for interactive use. It refuses dirty or previously
built checkouts, never stops unrelated processes and does not change cluster
permissions. This is an unsigned source build, not an anonymous binary
release. This pinned source includes the dev-only WebSocket security update ([#369](https://github.com/avaargsh/compute-control-panel/pull/369)).

## Actual product preview / 真实运行截图

![CCP synthetic GPU resource report, light desktop theme](docs/product/screenshots/demo-light-gpus-1440.png)

**Synthetic Demo:** actual Chromium screenshots of the verified React preview,
not device-health or production claims. See [desktop and mobile screenshots,
both themes, Demo and fixture-backed Live](docs/product/screenshots/README.md)
from the [successful main CI run](https://github.com/avaargsh/compute-control-panel/actions/runs/51565588913)
at `ae01de403ecfd5811008bfb0ba09244f231a2b09`.

**Verified fixed Linux/amd64 React preview:** the same run produced the
native preview, Docker image and Helm reader chart. Actions archives require
authorized GitHub access and have finite retention; they are historical
evidence, not a permanent download or signed Release. Use the fixed-source
install above, or [verify a retained archive](docs/operations/REACT-PREVIEW-BUNDLE.md#verified-fixed-preview).
No physical GPU or production acceptance is claimed.

## Try the local Demo

The synthetic-only Dashboard, Clusters and GPUs preview is available on `main`. It needs a Go toolchain matching `go.mod` (Go 1.27.0 or newer), but no Kubernetes cluster, GPU, PostgreSQL or cloud credentials. GitHub Go validation pins Go 1.27.5 with `GOTOOLCHAIN=local`.

Run `make doctor` first. It checks local tool prerequisites for the documented paths and does not install software or start containers.

```bash
make demo
```

That runs `go run ./cmd/ccp-demo -addr 127.0.0.1:8081`. Open `http://127.0.0.1:8081` on the same machine. See the [Demo Quickstart](docs/product/DEMO-CONSOLE-QUICKSTART.md) for verification and limitations. This is not an authenticated live Console; never expose the Demo publicly.

Docker Engine on Linux, without a local Go toolchain, can run the same preview. See [Docker Demo](docs/operations/docker-demo.md). The container still binds only `127.0.0.1`, does not use PostgreSQL or Kubernetes, and does not show physical GPU readiness.

## Try the React Console preview / 体验 React 控制台

Use the Go SDK from `go.mod` and Node.js 22 with npm. From the same checkout:

```bash
make doctor
(cd web && npm ci --no-audit --no-fund)
make build-react
bin/react/ccp-demo -addr 127.0.0.1:8081 -ui-react
```

Open **http://127.0.0.1:8081**. Choose **GPUs** to filter extended resource reports
and expand **查看上报证据**; all Demo observations are synthetic. The original
`make demo` stays available without frontend dependencies. For an extracted
React preview archive and the authenticated installation, see the
[React preview bundle guide](docs/operations/REACT-PREVIEW-BUNDLE.md). Use only
actual screenshots captured from the matching preview build; do not substitute
a concept image or a screenshot of an unrelated version.

## Local checks

From a checkout that contains the Makefile, select an installed Go SDK on PATH. These targets set `GOTOOLCHAIN=local` and do not download a different Go toolchain:

```bash
make help
make lint   # gofmt -l ., go vet ./..., go mod verify
make test   # go test -race -count=1 ./...
make build  # writes bin/ccp-demo, bin/ccp-console, bin/compute-control-panel, bin/migrate, bin/kueue-observe, bin/ccp-pd-cleanup
make clean  # deletes bin/ only; it does not clear the Go build cache
```

`bin/compute-control-panel -version` prints `<binary> <version> (commit <sha>[, dirty], built <date>)` and exits. `make build` embeds those values with `-ldflags` (`VERSION` defaults to `git describe --tags --always --dirty`, or `dev` when git is unavailable; `DATE` is UTC and honors `SOURCE_DATE_EPOCH` as non-negative decimal Unix seconds; an invalid value stops the build before writing binaries). `ccp-demo`, `ccp-console`, `migrate`, `kueue-observe`, and `ccp-pd-cleanup` accept the same standalone flag. In the integrated candidate checkout, install the source-built binaries into a directory of your choice:

```bash
GOBIN="$(pwd)/bin" GOTOOLCHAIN=local go install ./cmd/ccp-demo ./cmd/ccp-console ./cmd/compute-control-panel ./cmd/migrate ./cmd/kueue-observe ./cmd/ccp-pd-cleanup
```

The offline Benchmark CLI is an opt-in source build: `make build-benchmark`, then `bin/ccp-benchmark --version`. Use `-help`, `memory -help`, `scan -help`, or `calibrate -help` to inspect its commands. Its analytical and sampled reports are UNATTESTED; it does not authorize resources or attest GPU readiness. It is not included in the five-binary candidate archive. Run `make clean` before packaging.

Checkout installs and `go run` builds leave the linker values unset and fall back to Go build info. For `migrate`, use `-h`/`--help` or `-version`/`--version` alone. All other arguments are rejected before any database access.

`make lint` and `make test` do not start PostgreSQL or a kind cluster. Tests that need `DATABASE_URL` skip when it is unset, so a passing local `make test` is the race command from Go validation, not that whole job. The job also applies migrations, checks schema constraints, and repeats the SIGKILL recovery test. Kind workflows are separate and are not invoked by these targets.

To run that PostgreSQL portion locally, follow [Local PostgreSQL validation](docs/operations/LOCAL-POSTGRES-VALIDATION.md). It starts disposable PostgreSQL 16, creates the roles the workflow provisions, applies migrations, checks schema constraints, and runs the same race and SIGKILL commands with `DATABASE_URL` set.

`bin/compute-control-panel` serves `GET /livez`, `GET /readyz`, and `GET /api/v1/meta`. It listens on `127.0.0.1:8080` unless `LISTEN_ADDR` is set. For a free local port, run `LISTEN_ADDR=127.0.0.1:0 bin/compute-control-panel` and use the address printed in the startup log. It does not mount workload, provider, host-session, or receipt handlers. `bin/kueue-observe` is a one-shot read-only Kubernetes Job observer. With no flags it exits before contacting Kubernetes (`all Job identity and credential-path flags are required`). In-cluster execution was not verified.

`bin/ccp-pd-cleanup` is an operator-configured, exact-JobSet cleanup consumer. It requires two independent restricted PostgreSQL credentials and a name-scoped Kubernetes ServiceAccount. See [PD cleanup worker operation](docs/operations/PD-CLEANUP-WORKER.md) for candidate installation and configuration. It does not accept cleanup requests, activate JobSets, or attest physical GPU release.

The opt-in `bin/ccp-console` is a separate, loopback-only HTTPS Live Console, not the synthetic Docker image or a production API. Follow the [Live Console quickstart](docs/product/LIVE-CONSOLE-LOCAL-QUICKSTART.md). The candidate `bin/compute-control-panel --check-pool-database` command is a read-only deployment check; see [Pool evidence candidate](docs/product/POOL-EVIDENCE-FILE-CANDIDATE.md). Neither command enables the default Pool API.

### Candidate binary bundle (native Linux)

The integrated draft checkout can produce a local, checksummed archive with
the five binaries and matching numbered migrations. This is not a production
release and excludes experimental Pool SQL. Archive layout and extraction
checks are in the [Candidate bundle guide](docs/operations/CANDIDATE-BUNDLE.md).

`make package` needs all of the following:

- A clean Git checkout. Any tracked change or untracked file stops it with `candidate packaging requires a clean source checkout`.
- No `bin/` directory. `make clean` deletes `bin/` only.
- No existing `dist/ccp-candidate-<full SHA>-linux-<arch>.tar.gz` or adjacent `.sha256` file. `make clean` does not delete `dist/`. An existing pair stops the build with `candidate bundle already exists; refusing to overwrite`. Remove that pair before rebuilding the same revision.
- A native Linux Go toolchain on `PATH` that satisfies `go.mod` (Go 1.27.0 or newer). The Makefile sets `GOTOOLCHAIN=local` and does not download another toolchain. GitHub Go validation pins Go 1.27.5. Go 1.22.2 stops before any binary is linked (example Makefile line updated to the current recipe):

```text
go: go.mod requires go >= 1.27.0 (running go 1.22.2; GOTOOLCHAIN=local)
make: *** [Makefile:63: package] Error 2
```

That failure still creates an empty `bin/`. The next `make package` then stops with `candidate packaging requires no existing bin/; use make clean first`. Run `make clean` before retrying. The first successful build on an empty module cache downloads modules and prints `all modules verified`.

From the checkout root:

```bash
make clean
make package
```

`make clean` is a no-op when `bin/` is already absent. The build prints an `OK` line for each archived file, then ends with one status line and the two archive paths:

```text
candidate_bundle=PASS source_sha=<full SHA> os=linux arch=<arch> production=false
dist/ccp-candidate-<full SHA>-linux-<arch>.tar.gz
dist/ccp-candidate-<full SHA>-linux-<arch>.tar.gz.sha256
```

`<full SHA>` is `git rev-parse HEAD`. `production=false` means the archive is not a production release. The same run leaves `bin/ccp-demo`, `bin/ccp-console`, `bin/compute-control-panel`, `bin/migrate`, and `bin/kueue-observe` in place for the migration steps below.

Verify the checksum and the migrate binary. The checksum file names the archive basename, so `sha256sum -c` runs in `dist/`:

```bash
bin/migrate --version
archive="ccp-candidate-$(git rev-parse HEAD)-linux-$(go env GOARCH).tar.gz"
( cd dist && sha256sum -c "$archive.sha256" )
```

`bin/migrate --version` prints one line and exits 0:

```text
migrate candidate-<full SHA> (commit <full SHA>, built <UTC timestamp>)
```

The timestamp is the source commit time in UTC. `ccp-demo`, `ccp-console`, `compute-control-panel`, and `kueue-observe` print the same `candidate-<full SHA>` form. `sha256sum -c` prints `<archive>: OK`.

For a downloaded CI candidate, obtain its source SHA and inner archive SHA-256 independently from the trusted installation-validation record (not the archive's adjacent checksum file). Verify the exact bytes and their manifest with the trusted checkout's verifier before running any binary:

```bash
python3 scripts/verify-candidate.py "dist/$archive" \
  --expect-source "$trusted_source_sha" \
  --expect-archive-sha256 "$trusted_archive_sha256"
```

Both variables must be the independently recorded values for the downloaded candidate. A mismatched digest fails before extraction. The candidate verifier does not establish a production release or a verified release signature; candidate bundles remain non-production.

### Apply the database migrations

The installed `migrate` binary requires **PostgreSQL 16 or newer** and rejects older servers before applying any migration. It does not include the SQL files. Use the `migrations/` directory from the **same checkout** used to build the binary. `make package` above leaves that binary at `bin/migrate`. This section installs the numbered schema on a disposable database. It is not the race and SIGKILL reproduction in [Local PostgreSQL validation](docs/operations/LOCAL-POSTGRES-VALIDATION.md).

For a first run on a **fresh, disposable PostgreSQL instance**, provision the six restricted roles separately as a database administrator. PostgreSQL roles are cluster-wide; do not run these statements against a shared instance. These examples set no passwords or memberships and do not configure runtime service authentication. For an existing instance, ask its DBA to check any existing roles against the migration requirements rather than recreating or changing them.

Use a PostgreSQL 16 or newer installation that provides `psql` and OpenSSL on `PATH`. Run this as a normal OS user in a fresh Bash shell. It creates a private, disposable database and listens only on loopback. Do not reuse a shared server. Stop if any startup command fails or if port 54329 is occupied.

On Ubuntu 24.04, `postgresql-16` puts `psql` on `PATH` and leaves `initdb` and `pg_ctl` in `/usr/lib/postgresql/16/bin`. Without that directory, the next block exits 127 and prints `initdb: command not found`. The `PATH` assignment below selects those binaries. `pg_ctl` then prints `server started`.

```bash
export PATH="/usr/lib/postgresql/16/bin:$PATH"
ccp_db="$(mktemp -d)"
export PGPASSWORD="$(openssl rand -hex 24)"
test -n "$PGPASSWORD"
( umask 077; printf '%s\n' "$PGPASSWORD" > "$ccp_db/init-password" )
initdb -D "$ccp_db/data" --no-locale --encoding=UTF8 \
  --auth=scram-sha-256 --username=postgres --pwfile="$ccp_db/init-password"
rm -f "$ccp_db/init-password"
pg_ctl -D "$ccp_db/data" -l "$ccp_db/server.log" \
  -o "-h 127.0.0.1 -p 54329 -c unix_socket_directories=" -w start
```

Keep using the same shell. The local administrator password is random and comes from `PGPASSWORD`, not the URL. Do not print it or reuse it. These commands are only for the temporary database; they do not configure a production deployment.

`bin/migrate` does not run the role statements. Apply them with `psql`:

```bash
psql "postgres://postgres@127.0.0.1:54329/postgres?sslmode=disable" --set=ON_ERROR_STOP=1 <<'SQL'
CREATE ROLE ccp_provider_audit_owner NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
CREATE ROLE ccp_host_identity_guard_owner NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
CREATE ROLE ccp_host_session_guard_owner NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
CREATE ROLE ccp_host_session_writer LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
CREATE ROLE ccp_kueue_job_binding LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
CREATE ROLE ccp_dra_receipt_ingest LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
SQL
```

Each statement prints `CREATE ROLE`.

Then, from the checkout root, record the absolute paths and set the administrator URL for this disposable database:

```bash
ccp_checkout="$(pwd)"
export MIGRATIONS_DIR="$ccp_checkout/migrations"
export DATABASE_URL="postgres://postgres@127.0.0.1:54329/postgres?sslmode=disable"
"$ccp_checkout/bin/migrate" --help
"$ccp_checkout/bin/migrate"
"$ccp_checkout/bin/migrate"
```

`--help` exits 0, prints `Usage: migrate`, and does not contact PostgreSQL. Without `DATABASE_URL`, the next command exits 2 and prints `DATABASE_URL is required`. The first apply exits 0 and prints `INFO migrations complete` with `applied=` listing every numbered migration version. The second apply exits 0 and prints:

```text
INFO migrations complete applied=[]
```

The line starts with a local timestamp `YYYY/MM/DD HH:MM:SS`. `applied=[]` means no new migration was applied.

Confirm the ledger matches the checkout's numbered SQL files:

```bash
psql "$DATABASE_URL" --set=ON_ERROR_STOP=1 -Atc "SELECT count(*) FROM schema_migrations;"
set -- migrations/[0-9][0-9][0-9][0-9]_*.sql
echo "$#"
```

The two lines are the same integer. A mismatch means the ledger and this checkout differ.

With an absolute `MIGRATIONS_DIR` you can invoke the installed binary from any working directory. If unset, it looks for `./migrations` relative to your working directory. A missing directory, or one without SQL migrations, fails before contacting PostgreSQL. There is no dry-run or rollback command; help and version do not validate database connectivity.

Remove the disposable cluster and the local build outputs when finished. Only remove the temporary directory created by this procedure:

```bash
pg_ctl -D "${ccp_db:?missing temporary cluster path}/data" -m fast -w stop
rm -rf -- "$ccp_db"
unset PGPASSWORD DATABASE_URL MIGRATIONS_DIR ccp_db
make clean
rm -f "dist/ccp-candidate-$(git rev-parse HEAD)-linux-$(go env GOARCH).tar.gz" \
  "dist/ccp-candidate-$(git rev-parse HEAD)-linux-$(go env GOARCH).tar.gz.sha256"
```

The private temporary database, `bin/`, and the two listed artifacts are removed. Database installations and other clusters are unchanged.

## Interview highlights

- **Evidence-first Compute Economics**: Separates allocated GPU time, active time, attributable direct cost, reserved/unallocated capacity, and revenue/margin. Costing is derived from immutable, provenance-tracked evidence with exact decimal arithmetic; incomplete or contradictory evidence fails closed.
- **Strict authority boundaries**: Does not implement a custom scheduler. The control plane owns intent, reconciliation, allocation references, and economics; Kubernetes, Kueue, DRA/device plugins, and Providers remain authoritative for admission, placement, and resource realization.
- **Production-oriented foundations in main**: Atomic Workload acceptance with Outbox, SPIFFE identity, independent Provider audit writer role, generation-fenced state machines, UNKNOWN reconciliation invariants, and migration lineage guards.
- **Current honest status**: Go/PostgreSQL core, authenticated handlers, E1 policy/approval persistence, and deterministic cost calculator are implemented and CI-passing. Live Provider/Kueue/DRA evidence and production metering remain open (issues #3, #32, #33, #39).

## Product boundary

Owns compute provider registrations, pools, workload intent, allocation references, quota bindings, reconciliation, normalized compute evidence and workload-attributed economics. Kubernetes, Kueue, device plugins/DRA and provider APIs remain authoritative for actual scheduling, admission, placement and resource realization.

## Product intent

Evolve into an evidence-backed **Compute Economics Control Plane**:

**Compute Control Plane = Resource Control + Workload Control + Observability + Compute Economics.**

It answers:

- What capacity is registered, allocatable, admitted, placed, active, idle or unavailable?
- Which Workload/Project/Tenant consumed each accepted allocation, and what evidence supports that?
- What is the attributable direct compute cost for a Workload over a proven usage interval?
- How do comparable Provider/Pool/GPU-profile cost and effective throughput differ?
- Which capacity is reserved but unallocated, underused or economically unattractive?

This is additive. It must not introduce a custom scheduler or weaken Kubernetes, Kueue, DRA or Provider authority boundaries.

## Economic metric vocabulary

Keep these facts separate (do not collapse into one generic utilization number):

| Measure | Meaning | Evidence boundary |
|---|---|---|
| Allocated GPU time | Capacity assigned to an accepted Allocation | Durable Allocation lifecycle |
| Active GPU time | Allocated time weighted by a named activity signal | Timestamped telemetry with source/adapter provenance |
| Effective workload output | Useful output (e.g. tokens/s) | Workload-linked benchmark or execution evidence |
| Attributable direct cost | Usage inside Provider liability ∩ proven Workload attribution, priced by effective-dated rate | Trusted Provider + Kueue + K8s + device evidence |
| Reserved / unallocated cost | Provider liability outside proven Workload attribution | Provider lease / reservation evidence |
| Revenue and gross margin | Customer charge less attributable cost | Explicit commercial contract evidence |

Initial scope is intentionally narrow: whole-GPU quantities and fixed allocated-GPU-hour Provider rates. Fractional/MIG, tiered pricing, billing and revenue recognition require separate versioned contracts. Financial values use exact decimal arithmetic; incomplete evidence fails closed; corrections are append-only.

## Authority boundaries

- **Compute Control Plane**: ComputeProvider, Pool, Profile, Workload, Allocation, ComputeOperation, reconciliation, trusted-evidence references, UsageInterval, WorkloadCostEntry.
- **Provider**: native resource identity, lease/cost-liability, operation outcome.
- **Kueue**: queue admission and quota (not Pod placement or device ownership).
- **Kubernetes scheduler**: Pod placement and binding.
- **DRA / device plugin**: device claim and assignment evidence.
- **Agent Control Plane / Runtime**: Agent/Session/Run identity (Compute only stores authenticated external references).
- **EngageGuard**: protected-action Permit and operation evidence.

A provider ACK, PENDING Allocation, Pod request or queue admission alone is not proof of GPU allocation, attribution, readiness or release.

## Architecture principles

- Go API + controller/reconciler; PostgreSQL as domain store.
- Kubernetes + Kueue as initial admission/execution substrate.
- GPU support is an adapter, not a custom scheduler.
- Provider operations are idempotent, durable and reconciled; ambiguous outcomes stay UNKNOWN.
- Tenant/Project identity comes from authenticated service identity, never from client payload.
- Cost is derived from immutable evidence and effective-dated rates.

## Current status (2026-11-24)

Historical status snapshot, retained for engineering context; not the current production-readiness claim.

Main at that checkpoint: `04b4608fd8debdb30080e090fc33359c33157fed` (documentation alignment for HostIdentity TLS 1.3). Runtime hardening is in `48e3ba6c49291cd3451e396f669f2862470b0e06` (PR #205 DRA Receipt transport; PR #206 HostSession TLS 1.3). Post-runtime-merge [Go Validation #45358412924](https://github.com/avaargsh/compute-control-panel/actions/runs/45358412924) completed successfully, including PostgreSQL 16 migrations, static analysis, race-enabled tests and SIGKILL recovery.

Implemented and CI-verified foundations:

- Go/PostgreSQL control-plane foundation, Workload acceptance/Outbox, Provider lifecycle primitives, operation journaling and migration lineage checks.
- HostIdentity immutable Provider-scoped bindings, durable HostSession epochs and heartbeat receipts, authenticated subject grants, host-only certificate verification and CRL revocation checks. The standalone HostSession ingress remains unmounted; the handler rejects TLS below 1.3. CRL monotonicity/rollback protection is currently in-process only.
- DRA NodeUnprepare receipt journal, DBA-provisioned source-key checks, signed receipt correlation and read-only same-transaction release preflight. The standalone receipt ingress requires verified SPIFFE mTLS, TLS 1.3 and exactly one `application/json` Content-Type; it remains unmounted and evidence-only.
- Kueue/Kubernetes/DRA observation and correlation primitives, including admission/placement separation, UID/resourceVersion checks and fail-closed release prerequisites.

Not yet accepted as production capability:

- A production authenticated Provider adapter with authoritative Inspect and exact-UID cleanup/reconciliation.
- A production DRA receipt evidence resolver and authenticated collector pipeline that ties a real driver RPC result to independently observed device deallocation.
- Real-cluster Kueue/Kubernetes/DRA GPU allocation, release and restart evidence. Simulated DRA/kind tests are not physical GPU acceptance.
- Durable cross-restart CRL anti-rollback, independent hardware attestation and production mounting of the HostSession listener.
- Production tenant-isolation acceptance, the complete E1 trusted-source authorization gate and Cost FINAL eligibility.

Governance:

- GitHub currently reports `main.protected=false` and `GET /rulesets` returns no rulesets. Issue [#166](https://github.com/avaargsh/compute-control-panel/issues/166) is open because required-check enforcement acceptance remains unmet.
- Green Go, Migration Lineage and Main PR Evidence workflows are real test results, but they are not required GitHub merge checks while branch protection/rulesets are absent.

Key open gates:

- [#166 main branch ruleset enforcement](https://github.com/avaargsh/compute-control-panel/issues/166)
- [#3 P0 integration gate](https://github.com/avaargsh/compute-control-panel/issues/3)
- [#32 Provider readiness / reclamation](https://github.com/avaargsh/compute-control-panel/issues/32)
- [#33 Kubernetes/Kueue/DRA evidence](https://github.com/avaargsh/compute-control-panel/issues/33)
- [#39 E1 trusted evidence policy and source authentication](https://github.com/avaargsh/compute-control-panel/issues/39)
- [#182 HostIdentity enrollment and durable session fencing](https://github.com/avaargsh/compute-control-panel/issues/182)

Older issue/PR descriptions are snapshots, not live status. Do not infer physical GPU allocation/release, production listener readiness or financial finality from CI alone.

## Delivery sequence

1. **P0** — durable resource control (authenticated acceptance, idempotency, Outbox/Inbox, UNKNOWN reconciliation).
2. **P0** — trusted allocation evidence (real Provider inspect + exact Kueue/K8s/DRA evidence).
3. **P1** — immutable evidence persistence with provenance and replay safety.
4. **P1** — cost ledger (WorkloadCostEntry from complete UsageIntervals; append-only corrections).
5. **P1** — utilization and effectiveness (normalized telemetry with explicit trust).
6. **P2** — commercial economics (sell rates, revenue, margin) only after commercial evidence exists.
7. **P2** — cross-plane attribution with Agent Runtime (without transferring Run identity).

## Non-negotiable invariants

1. No custom scheduler; preserve Kubernetes and Kueue authority boundaries.
2. UNKNOWN must be inspected/reconciled before retry; never blindly retry an ambiguous side effect.
3. Stale generations cannot overwrite current Workload state.
4. DELETE finality requires absence of the exact Provider resource UID plus applicable release evidence.
5. FakeProvider is test-only until a real authenticated Provider adapter exists.
6. A single PostgreSQL transaction does not provide distributed exactly-once delivery.
7. PENDING, UNKNOWN, RELEASING, queue admission, Pod placement and device allocation remain separate facts.
8. No Workload cost posting without complete, tenant-scoped, digest-bound evidence and full rate coverage.
9. Provider liability after Workload attribution ends belongs to reserved/unallocated accounting.
10. Revenue and gross margin require explicit commercial source evidence.

## Retired repository

`gpu-compute-platform` is retired. All new Compute implementation, adapters, economics and release evidence belong here. See [migration matrix](docs/migration/GPU-COMPUTE-PLATFORM-CONSOLIDATION.md).

## Documentation

Setup, local checks, and pull requests: [CONTRIBUTING.md](CONTRIBUTING.md).

Changes merged to `main`: [CHANGELOG.md](CHANGELOG.md).

Start with the [documentation index](docs/README.md) for a map of architecture, contracts, operations and testing docs.

Key entry points:

- [Architecture baseline](docs/architecture/BASELINE.md)
- [Domain ownership](docs/architecture/DOMAIN-OWNERSHIP.md)
- [Cross-repository ownership ADR](docs/adr/ADR-001-CROSS-REPO-OWNERSHIP.md)
- [OpenAPI + schemas](docs/contracts/openapi.json)
- [Reliability acceptance](docs/testing/RELIABILITY-ACCEPTANCE.md)

These are design contracts; external acceptance (live Provider/Kueue/DRA, production tenant isolation) remains open.

## License

Compute Control Panel project code is licensed under the [Apache License, Version 2.0](LICENSE). See [NOTICE](NOTICE) for attribution. Third-party components retain their own license terms and notices. This project license is not a claim that the complete distribution's third-party license inventory has been cleared.
