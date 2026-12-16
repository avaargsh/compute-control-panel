# Contributing

This guide is how to clone the repository, run the local checks, try the synthetic Demo, and open a pull request. The toolchain, `make help`, `make build`, `make lint`, `make test`, `make demo`, `make clean`, and Node static checks below were run on a fresh checkout of `main` at `57a4f77f1cd6f0f93f2259a208b3823563659e30`. PostgreSQL, kind, Docker, and the Python unittest counts later in this guide were not re-run on that checkout. Those paragraphs still describe the earlier checkout `f69714346419ba73cd375514876956527bb4d37d`. The current Make help reflects the opt-in React and offline Benchmark build targets; example Makefile line references below are updated to the current recipes, while the recorded execution results remain historical.

## License

Compute Control Panel project code is licensed under the [Apache License, Version 2.0](LICENSE). See [NOTICE](NOTICE) for attribution. Third-party components retain their own license terms and notices.

## Prerequisites

Install these before the local loop. Run `make doctor` first from a checkout. It reports local tool prerequisites for the documented paths and does not install software:

- Git
- Make (the root [`Makefile`](Makefile) is the local entry point)
- Go **1.27.0 or newer**. [`go.mod`](go.mod) declares `go 1.27.0`. GitHub Actions installs Go **1.27.5** and sets `GOTOOLCHAIN=local` in [`.github/workflows/go.yml`](.github/workflows/go.yml), [`.github/workflows/inventory-kind-smoke.yml`](.github/workflows/inventory-kind-smoke.yml), and [`.github/workflows/kueue-kind-smoke.yml`](.github/workflows/kueue-kind-smoke.yml). The Makefile does not download a toolchain.
- Python 3, for the workflow unit tests below. Contract validation pins Python 3.12 in [`.github/workflows/contracts.yml`](.github/workflows/contracts.yml). The checks here used Python 3.12.3.

The check at `57a4f77f1cd6f0f93f2259a208b3823563659e30` put Go 1.27.4 first on `PATH`. `GOTOOLCHAIN=local go version` printed `go version go1.27.4 linux/amd64`. `/usr/bin/go` on that machine is older (`go version go1.22.2 linux/amd64`). `make` sets `GOTOOLCHAIN=local`, so it does not use a toolchain that plain `go version` would download. With `/usr/bin/go` first on `PATH`, `make demo` stops before listening:

```text
Starting synthetic Demo Console. Open http://127.0.0.1:8081 in a browser on this machine.
This process is not production, is not authenticated, and rejects non-loopback binds.
go run ./cmd/ccp-demo -addr 127.0.0.1:8081
go: go.mod requires go >= 1.27.0 (running go 1.22.2; GOTOOLCHAIN=local)
make: *** [Makefile:80: demo] Error 1
```

Install a Go release that is 1.27.0 or newer and select it on `PATH` before the Make targets. CI itself pins 1.27.5.

For the existing Go build, Node.js is required only for the Demo Console static checks. [The Demo quickstart](docs/product/DEMO-CONSOLE-QUICKSTART.md) says Node.js 22 or newer. The check at this commit used Node `v22.23.5`. `make demo` itself does not need Node, npm, PostgreSQL, Kubernetes, or a GPU. For the opt-in React preview, Node 22 and a locked `npm ci` in `web/` are needed only at build time; see [React Console V0](docs/product/REACT-CONSOLE-V0.md).

### PostgreSQL (optional)

`make lint`, `make test`, and `make demo` do not start PostgreSQL. The Go validation workflow does. Its service container is `postgres:16-alpine`. The job creates dedicated roles, runs `go run ./cmd/migrate` twice, and applies [`migrations/tests/0001_compute_core_constraints.sql`](migrations/tests/0001_compute_core_constraints.sql). That database half of the job was not run for this guide (`psql` was not installed).

Go tests that need a database skip when `DATABASE_URL` is unset, and the package still reports `ok`. A `go test -count=1 -v ./...` run with `DATABASE_URL` unset printed these skip reasons:

- `DATABASE_URL is not configured; PostgreSQL integration test skipped`
- `DATABASE_URL not configured`
- `DATABASE_URL not configured; PostgreSQL integration unavailable`
- `disposable PostgreSQL DATABASE_URL not configured`

`TestSIGKILLRecoveryLeaseIsFencedBeforeInspection` is one of those skips (`DATABASE_URL not configured` from `internal/recovery/worker_test.go`). The workflow runs it with `DATABASE_URL` set:

```text
go test -race -count=3 -run '^TestSIGKILLRecoveryLeaseIsFencedBeforeInspection$' ./internal/recovery
```

Running that command on this machine, with `DATABASE_URL` unset, exited 0 (`ok github.com/avaargsh/compute-control-panel/internal/recovery`). That exit does not reproduce the CI recovery run. The `release-fence-source` job in [`.github/workflows/go.yml`](.github/workflows/go.yml) runs further PostgreSQL tests on pull requests and fails the job if those tests skip.

### kind and Kueue (optional)

`make test` does not install kind, start a cluster, or run the Kueue controller. Those workflows are separate.

**Kubernetes inventory.** [`.github/workflows/inventory-kind-smoke.yml`](.github/workflows/inventory-kind-smoke.yml) runs on a pull request that changes that workflow, [`scripts/kubeinventory_kind_smoke.sh`](scripts/kubeinventory_kind_smoke.sh), `internal/kubeinventory/**`, or `internal/observation/**`. It installs kind v0.30.0 and runs `CCP_DISPOSABLE_KIND_SMOKE=1 bash scripts/kubeinventory_kind_smoke.sh`. Without that variable the script prints `CCP_DISPOSABLE_KIND_SMOKE=1 is required` and exits 2. The script also requires `kind`, `kubectl`, `go`, `git`, and `base64`, and it refuses an existing cluster. See [docs/testing/KUBEINVENTORY-KIND-L2.md](docs/testing/KUBEINVENTORY-KIND-L2.md).

Inside `go test`, these inventory tests skip unless `CCP_KIND_INVENTORY_SMOKE=1` (the smoke script sets it, along with the API, CA, and token-file variables):

- `TestKindInventoryLeastPrivilege` — `requires a disposable kind cluster and short-lived service-account tokens`
- `TestKindNodeLeaseUIDPinnedRead` — `requires opt-in disposable kind Node list and pinned Lease GET RBAC`

**Kueue controller smoke.** [`.github/workflows/kueue-kind-smoke.yml`](.github/workflows/kueue-kind-smoke.yml) runs for pull requests whose base is `main` (opened, synchronize, reopened, ready for review, or edited). A scope job classifies the diff. [`.github/scripts/kueue_kind_gate.py`](.github/scripts/kueue_kind_gate.py) treats the pull request as documentation-only when every changed path is `README.md` or a `docs/**/*.md` file. In that case the disposable kind job is skipped and the verdict job succeeds. Any other path, including a root file such as `CONTRIBUTING.md`, classifies kind as required. The required job installs kind v0.30.0 and runs `CCP_DISPOSABLE_KIND_SMOKE=1 bash scripts/kueue_kind_smoke.sh`. The workflow names that step `Kubernetes 1.34 / Kueue v0.19.6 + simulated DRA v0.2.0 + PG16 (disposable)`.

`scripts/kueue_kind_smoke.sh` with `CCP_DISPOSABLE_KIND_SMOKE=0` prints `Explicit CCP_DISPOSABLE_KIND_SMOKE=1 required` and exits 2. With `CCP_DISPOSABLE_KIND_SMOKE=1` and no `kind` binary, it prints `missing kind` and exits 2 before creating a cluster. The script also requires `kubectl`, `jq`, `go`, `docker`, `curl`, and `git`. This machine had neither `docker` nor `kind`, so the cluster was not started. Passing that smoke is not physical GPU readiness. See [docs/testing/KUEUE-INCLUSTER-READONLY.md](docs/testing/KUEUE-INCLUSTER-READONLY.md).

These Go tests stay skipped during ordinary `go test` and run only under the disposable harness:

- `TestPDPostgresKubeJobSetGolden` and `TestPDPostgresKubeJobSetFaults` skip with `requires disposable Kind + PostgreSQL integration harness` when `CCP_PD_KIND_API_URL` is empty. When that variable is set they also require `CCP_DISPOSABLE_KIND_SMOKE=1` and the rest of the harness variables.
- `TestDisposablePDStageProcess` and `TestDisposablePDFaultProcess` skip with `requires disposable golden test parent` unless `CCP_PD_KIND_STAGE_CHILD=1`.

`make build` produces `bin/kueue-observe`. With no flags it exits 1 and prints `kueue-observe: read-only observation failed: all Job identity and credential-path flags are required`. It does not contact a cluster in that case.

## Clone, build, test, and run the Demo

```bash
git clone https://github.com/avaargsh/compute-control-panel.git
cd compute-control-panel
make build
make lint
make test
make demo
```

`git rev-parse HEAD` in the checkout used for these commands printed `57a4f77f1cd6f0f93f2259a208b3823563659e30`. The Make targets were run there with Go 1.27.4.

The integrated candidate adds the source-built cleanup command. `make help` prints:

```text
Targets:
  make doctor - check local tool prerequisites (read-only; does not install or start anything)
  make build  - compile ccp-demo, ccp-console, compute-control-panel, migrate, kueue-observe, and ccp-pd-cleanup into bin/
               VERSION defaults to git describe --tags --always --dirty, or dev when git is unavailable.
               Override with: make build VERSION=<version>
  make build-react - build opt-in embedded React Console binaries in bin/react/ (run npm ci in web/ first)
  make package - build an unsigned native Linux candidate bundle in dist/ (clean source, no bin/)
  make build-benchmark - compile offline report CLI into bin/ (not included in candidate package)
  make lint   - gofmt -l ., go vet ./..., and go mod verify (no database, no cluster)
  make test   - go test -race -count=1 ./... (PostgreSQL tests skip without DATABASE_URL)
  make demo   - synthetic Demo Console on 127.0.0.1:8081 (loopback only, not authenticated)
  make clean  - delete bin/ only; does not clear the Go build cache
```

Observed results on this checkout:

- `make build` wrote `bin/ccp-demo`, `bin/ccp-console`, `bin/compute-control-panel`, `bin/migrate`, and `bin/kueue-observe`. [`.gitignore`](.gitignore) ignores `/bin/` and `/dist/`. The integrated candidate also builds `bin/ccp-pd-cleanup` from source; see [PD cleanup worker operation](docs/operations/PD-CLEANUP-WORKER.md). The five-binary candidate bundle is unchanged.
- `make lint` ran `gofmt -l .`, `go vet ./...`, and `go mod verify`, and ended with `all modules verified`.
- `make test` exited 0. Every package with tests reported `ok`. `cmd/migrate` reported `ok`. `cmd/pd-jobset-provider-smoke`, `internal/identity`, and `internal/pdtest` reported `[no test files]`. This non-verbose run does not print skip text. Packages that need PostgreSQL or kind were not exercised. This is the race command from Go validation, not the full workflow: the workflow also migrates PostgreSQL 16 and repeats the SIGKILL recovery test.
- `make demo` stays in the foreground. Make prints `Starting synthetic Demo Console. Open http://127.0.0.1:8081 in a browser on this machine.` and `This process is not production, is not authenticated, and rejects non-loopback binds.` The process then prints `CCP Demo — synthetic observations only: http://127.0.0.1:8081` and `No production credentials, devices or Kubernetes resources are accessed.` The command is `go run ./cmd/ccp-demo -addr 127.0.0.1:8081`. It accepts only a `127.0.0.1` bind. Open `http://127.0.0.1:8081` on the same machine. A headless load of that URL showed Dashboard, Clusters, and GPUs navigation and the banner `模拟数据 · 非真实 GPU 监控`, with source `synthetic/demo`. It is not an authenticated console.

Check the synthetic API from another terminal:

```bash
curl -fsS http://127.0.0.1:8081/api/v1/observations
```

On this run, `GET /api/v1/observations` returned HTTP 200 with `"data_mode":"demo"` and every item `"source":"synthetic/demo"`. `GET /` returned HTTP 200. Stop the process with Ctrl-C. Make then reports `make: *** [Makefile:80: demo] Error 1` because the foreground server was interrupted.

`make clean` deletes `bin/` and leaves the Go build cache in place. After it ran, `bin/` was gone.

More on what the Demo does and does not show: [docs/product/DEMO-CONSOLE-QUICKSTART.md](docs/product/DEMO-CONSOLE-QUICKSTART.md) and the README sections [Try the local Demo](README.md#try-the-local-demo) and [Local checks](README.md#local-checks).

## What CI runs on a pull request

These workflows live in [`.github/workflows/`](.github/workflows). The README [current status](README.md#current-status-2026-11-24) says green Go, Migration Lineage, and Main PR Evidence workflows are real results and are not required GitHub merge checks while branch protection and rulesets are absent. Read that section for the live governance note. Do not treat a green check as physical GPU acceptance. The Demo Console row below was re-run at the commit in the introduction. The Python rows were not.

| Workflow | When a pull request runs it | Local equivalent that was run |
|---|---|---|
| [Go validation](.github/workflows/go.yml) | Every `pull_request` | `make lint`, `make test`, and the script unit tests below. The PostgreSQL 16 migrate, constraint, and non-skip recovery steps were not run locally. |
| [Contract validation](.github/workflows/contracts.yml) | Changes under `docs/contracts/**` or to the workflow file | The Python 3.12 commands below. 17 tests, `OK`. |
| [Demo Console static checks](.github/workflows/demo-console.yml) | Changes under `cmd/ccp-demo/**`, `cmd/ccp-console/**`, `internal/consoleauth/**`, `internal/kubeinventory/**`, `internal/httpapi/**`, `internal/consoleui/**`, `internal/demoinventory/**`, `internal/observation/**`, or to the workflow file | The Node commands below. 89 tests passed. |
| [Compute Economics Contract Validation](.github/workflows/compute-economics-contracts.yml) | Changes under the economics schema, registry, docs, or test paths listed in the workflow | The virtualenv commands below. 23 tests, `OK`. |
| [Kubernetes inventory real-kind L2](.github/workflows/inventory-kind-smoke.yml) | The inventory paths listed above | Not started. The script exits 2 until `CCP_DISPOSABLE_KIND_SMOKE=1`, and kind was not installed. |
| [Kueue real-controller kind smoke](.github/workflows/kueue-kind-smoke.yml) | Pull requests whose base is `main`. The kind cluster runs only when the scope job prints `kind=required`. | Not started. See the kind section above. |
| [Main PR evidence declaration](.github/workflows/main-pr-evidence.yml) | Pull requests whose base is `main` (opened, synchronize, reopened, edited, ready for review) | The evidence unit tests below. 19 tests, `OK`. The workflow also runs `python3 scripts/check_main_pr_evidence.py` on the GitHub event. |
| [Migration lineage guard](.github/workflows/migration-lineage.yml) | `pull_request_target` (opened, reopened, synchronize, edited). It checks out `main` and does not run pull-request code. | The migration cases are inside the `.github/scripts` unit tests below. The live guard calls `.github/scripts/check_migration_compat.py` with the pull-request head coordinates. |

Go validation's cluster-free steps match `make lint` and `make test`. The same workflow also runs:

```bash
python3 -m unittest discover -s .github/scripts -p 'test_*.py' -v
```

That command ran 31 tests and printed `OK`.

Contract validation, when those paths change:

```bash
python3 -m pip install --disable-pip-version-check -r docs/contracts/requirements-contracts.txt
python3 -m unittest discover -s docs/contracts/tests -v
```

The workflow installs [`docs/contracts/requirements-contracts.txt`](docs/contracts/requirements-contracts.txt) (`jsonschema[format]==4.26.0`) with Python 3.12 and then runs `python -m unittest discover -s docs/contracts/tests -v`. The local run used `python3` 3.12.3, printed `Ran 17 tests`, and `OK`.

Demo Console static checks, when those paths change:

```bash
node --check internal/consoleui/assets/app.js
node --test cmd/ccp-demo/app_test.cjs
```

`node --version` printed `v22.23.5`. `node --check` exited 0. `node --test` passed 89 tests. The workflow also checks that these strings are present: `模拟数据 · 非真实 GPU 监控` in `internal/consoleui/assets/index.html`, `readObservationSnapshot("demo")` in `internal/consoleui/assets/app.js`, and both `host != "127.0.0.1"` and `No production credentials` in `cmd/ccp-demo/main.go`. Each of those checks matched on this checkout.

Economics contract validation, when those paths change:

```bash
python3 -m venv .venv
.venv/bin/python -m pip install --disable-pip-version-check -r requirements-compute-economics.txt
.venv/bin/python -m unittest discover -s scripts -p 'test_compute_economics_contracts.py' -v
```

That ran 23 tests and printed `OK` on the earlier checkout named above; that count was not re-run here. `.venv` is created in the checkout. [`.gitignore`](.gitignore) ignores `/bin/` and `/dist/`, not `.venv`, so leave `.venv` uncommitted.

Main PR evidence unit tests:

```bash
python3 -m unittest discover -s tests -p 'test_main_pr_evidence.py' -v
```

That ran 19 tests and printed `OK`. [`scripts/check_main_pr_evidence.py`](scripts/check_main_pr_evidence.py) returns success for a draft pull request and for a pull request whose base is not `main`. A ready-for-review pull request targeting `main` must include the template sections named in that script, and the target-branch line must be `main base=<40-character SHA> head=<40-character SHA>` for the commits GitHub reports.

## Change rules

Keep the pull request small. [AGENTS.md](AGENTS.md) says to make the smallest sufficient change and to use the existing contracts, dependencies, tests, and CI. [docs/operations/PR-RELEASE-GATES-2026-11-05.md](docs/operations/PR-RELEASE-GATES-2026-11-05.md) says to merge only a tightly scoped, independently safe slice.

Use the checklist in [`.github/PULL_REQUEST_TEMPLATE.md`](.github/PULL_REQUEST_TEMPLATE.md). The template says it is a review checklist, not an enforced required status check. Draft pull requests may leave the governance fields incomplete until the pull request is ready. A ready pull request targeting `main` fills `main base=<SHA> head=<SHA>` with the current 40-character base and head SHAs, and updates that line when the commits change.

Link a related issue as `Refs #N`. Pull request descriptions in this repository use that form. GitHub closes an issue when a merged pull request uses a closing keyword (the fix, close, and resolve families) next to the issue number. A slice often relates to a gate that must stay open, including the gates listed in the README [current status](README.md#current-status-2026-11-24). `Refs #N` records the link and leaves the issue open.

Keep the product boundary, the authority boundaries, and the non-negotiable invariants in the README. Link them from the pull request. Do not paste a second copy into the change:

- [Product boundary](README.md#product-boundary)
- [Authority boundaries](README.md#authority-boundaries)
- [Non-negotiable invariants](README.md#non-negotiable-invariants)

Out of scope for a change in this repository, as stated in the README and [AGENTS.md](AGENTS.md):

- CCP owns Provider, Pool, Workload, and Allocation authority. Do not add a second scheduler, a second provider lifecycle authority, or a billing engine.
- Kubernetes, Kueue, DRA and device plugins, and provider APIs remain the authorities for admission, placement, and resource realization. Do not infer physical GPU readiness from repository tests.
- The Agent Control Plane and Runtime own Agent, Session, and Run identity. EngageGuard owns a protected-action Permit. Compute stores authenticated external references.
- The initial economics scope is whole-GPU quantities and fixed allocated-GPU-hour rates. Fractional GPU and MIG, tiered pricing, billing, and revenue recognition need their own versioned contracts. See [Economic metric vocabulary](README.md#economic-metric-vocabulary).
- FakeProvider stays test-only until a real authenticated Provider adapter exists (invariant 5 in the README).
- `gpu-compute-platform` is retired. New Compute work belongs in this repository. See [docs/migration/GPU-COMPUTE-PLATFORM-CONSOLIDATION.md](docs/migration/GPU-COMPUTE-PLATFORM-CONSOLIDATION.md).
- Do not deploy or change production resources without an explicit authorization to do so.

Create a branch from the default branch `main`, commit, push, and open a pull request to `main`. Fill in the pull request template. The migration lineage guard compares migration version, name, and blob identity with current `main`, including for a stacked pull request.

## Where the docs live

Start with [docs/README.md](docs/README.md). Documents under `docs/` are design contracts and architecture decisions. Implementation status lives in the README and the linked issues.

| Path | What it holds |
|---|---|
| [`docs/acceptance/`](docs/acceptance) | Dated acceptance notes, including interview boundaries and regression matrices |
| [`docs/adr/`](docs/adr) | Architecture decision records. Start with [ADR-001](docs/adr/ADR-001-CROSS-REPO-OWNERSHIP.md). |
| [`docs/architecture/`](docs/architecture) | Authority, domain ownership, state machines, and economics. [`compute-economics/`](docs/architecture/compute-economics) holds cost and usage evidence detail. Start with [BASELINE.md](docs/architecture/BASELINE.md). |
| [`docs/contracts/`](docs/contracts) | OpenAPI, JSON Schemas, fixtures, and contract tests. [openapi.json](docs/contracts/openapi.json) is the API contract file. |
| [`docs/implementation/`](docs/implementation) | Go foundation and Kubernetes inventory notes. Start with [GO-FOUNDATION.md](docs/implementation/GO-FOUNDATION.md). |
| [`docs/migration/`](docs/migration) | Consolidation from the retired `gpu-compute-platform` repository |
| [`docs/operations/`](docs/operations) | SPIFFE workload identity provisioning and the PR/release-gate checkpoint |
| [`docs/product/`](docs/product) | The local Demo Console quickstart |
| [`docs/security/`](docs/security) | The proposed console session boundary, [CONSOLE-SESSION-V0.md](docs/security/CONSOLE-SESSION-V0.md) |
| [`docs/testing/`](docs/testing) | Reliability and kind/Kueue/DRA acceptance notes. Start with [RELIABILITY-ACCEPTANCE.md](docs/testing/RELIABILITY-ACCEPTANCE.md). |

The index in [docs/README.md](docs/README.md) also gives a reading order. Its directory tree does not list `acceptance/`, `product/`, or `security/`; those directories are in the table above.
