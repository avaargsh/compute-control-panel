# Command-line reference

This page is the command-line surface of the binaries under `cmd/` on this checkout. Flag names in each **Flags** section are the tokens those binaries print for `-h` and `--help`. They were captured by building each binary and running it. They are not inferred from comments.

Nothing described here performs real scheduling, writes DRA driver state, mounts a production HTTP API, or creates Kubernetes Workload custom resources (Workload CRs). Nothing here is evidence of physical GPU readiness. A passing test, a synthetic preview, or a disposable kind run does not change those boundaries.

| Binary | Audience | What a first run can do without a cluster |
| --- | --- | --- |
| `ccp-demo` | End users | Synthetic loopback preview |
| `ccp-console` | Operators | Help and version only; a live run needs local TLS files and a read-only Kubernetes API |
| `compute-control-panel` | Operators | Loopback metadata and health listener |
| `migrate` | Operators | Help and version only; applying migrations needs PostgreSQL |
| `kueue-observe` | Operators | Help and version only |
| `kueue-provider-smoke` | CI and test only | Refuses to run without the disposable-kind opt-in |
| `pd-jobset-provider-smoke` | CI and test only | Refuses to run without the disposable-kind opt-in |

Install the five user-facing binaries from a checkout, as the repository README describes:

```bash
GOBIN="$(pwd)/bin" GOTOOLCHAIN=local go install ./cmd/ccp-demo ./cmd/ccp-console ./cmd/compute-control-panel ./cmd/migrate ./cmd/kueue-observe
```

`make build` writes those five into `bin/`. It does not build the smoke binaries. Checkout installs and `go run` leave the linker version, commit, and date unset, and those binaries fall back to Go build info. The version line is `<binary> <version> (commit <sha>[, dirty], built <date>)`.

`internal/clidoc` test `TestCLIReferenceMatchesCommandHelp` builds every `cmd/` main package with `GOPROXY=off`, runs `-h` and `--help` with an empty environment, and compares flag tokens in that output with the backtick names in each binary's Flags section. A `cmd/` directory with `package main` and `func main` must be a level-2 heading here. The test does not contact a network, a cluster, or a database.

Binaries that use the Go `flag` package (`ccp-demo`, `ccp-console`, `kueue-observe`) accept both `-name` and `--name` for each registered name. On Go 1.27, the default flag set exits 0 for `-h` and `--help`, and exits 2 for an unknown flag. That package prints `Usage of <argv0>:`.

## ccp-demo

**Audience:** end users.

`ccp-demo` is an intentionally synthetic, loopback-only product preview of the Dashboard, Clusters, and GPUs screens. It is never an authenticated production control plane or a Kubernetes client. It loads no credentials and does not mount control-plane write APIs. Bind only `127.0.0.1`. Do not expose it publicly. See the [Demo Quickstart](../product/DEMO-CONSOLE-QUICKSTART.md).

`-h` and `--help` print the flag set on stderr and exit 0. `-version` and `--version` print the version line on stdout and exit 0. `VersionRequested` treats those as a version request when they appear before `--`, including together with other arguments, and returns before listening.

### Flags

| Flag | Help text |
| --- | --- |
| `-addr` | loopback-only Demo HTTP address (default `127.0.0.1:8081`) |
| `-version` | print version and exit |

### Help output

```text
Usage of ccp-demo:
  -addr string
    	loopback-only Demo HTTP address (default "127.0.0.1:8081")
  -version
    	print version and exit
```

### Inputs

This process reads no environment variables. The only input is `-addr`. The address must be `127.0.0.1` with a port from 0 through 65535. A port of 0 listens on an ephemeral port, and the startup line prints that address. Positional arguments are not rejected. They do not select a subcommand.

### Exit behavior

| Code | When the process records it |
| --- | --- |
| 0 | Help, version, or a clean shutdown after interrupt or `SIGTERM` |
| 1 | Invalid listen address, or the listener stops with an error |
| 2 | Unknown flag, from the Go flag package |

## ccp-console

**Audience:** operators.

`ccp-console` is an opt-in local HTTPS API for a single administrator. It does not mount routes in the default CCP service and it does not serve a Demo fallback. The process binds only `127.0.0.1`. The embedded read-only browser UI is disabled until `-ui-enable`. It does not allocate or release devices, and a Node inventory read does not claim physical GPU readiness. See the [Live Console quickstart](../product/LIVE-CONSOLE-LOCAL-QUICKSTART.md).

`-h` and `--help` print the flag set on stderr and exit 0. `-version` or `--version` must be the only argument. Combined with another flag, the process logs `console version requires a standalone -version or --version` and exits 2.

### Flags

| Flag | Help text |
| --- | --- |
| `-addr` | explicit loopback HTTPS address (default `127.0.0.1:8443`) |
| `-admin-bcrypt-file` | file containing pre-provisioned bcrypt verifier |
| `-admin-user` | configured administrator username |
| `-check-config` | validate local configuration without listening or contacting Kubernetes |
| `-check-node-source` | verify configured Kubernetes Node inventory read without listening |
| `-cluster` | trusted cluster ID |
| `-gpu-reference-enable` | explicitly enable local read-only GPU references (Linux only) |
| `-gpu-reference-namespace` | operator-bound Pod namespace |
| `-gpu-reference-node` | operator-pinned local Node name |
| `-gpu-reference-node-uid` | operator-pinned local Node UID |
| `-gpu-reference-resource` | one allowlisted GPU resource name |
| `-gpu-reference-socket` | local kubelet PodResources Unix socket |
| `-gpu-reference-token-file` | separate scoped ServiceAccount token file |
| `-gpu-resources` | comma-separated explicit extended resource names |
| `-kube-api` | Kubernetes HTTPS origin |
| `-kube-ca` | Kubernetes CA file |
| `-kube-token-file` | rotatable read-only ServiceAccount token file |
| `-project` | trusted project ID |
| `-tenant` | trusted tenant ID |
| `-tls-cert` | TLS certificate file |
| `-tls-key` | TLS private key file |
| `-ui-enable` | explicitly enable local read-only Live browser UI |
| `-version` | print build identity and exit (standalone flag) |

### Help output

```text
Usage of ccp-console:
  -addr string
    	explicit loopback HTTPS address (default "127.0.0.1:8443")
  -admin-bcrypt-file string
    	file containing pre-provisioned bcrypt verifier
  -admin-user string
    	configured administrator username
  -check-config
    	validate local configuration without listening or contacting Kubernetes
  -check-node-source
    	verify configured Kubernetes Node inventory read without listening
  -cluster string
    	trusted cluster ID
  -gpu-reference-enable
    	explicitly enable local read-only GPU references (Linux only)
  -gpu-reference-namespace string
    	operator-bound Pod namespace
  -gpu-reference-node string
    	operator-pinned local Node name
  -gpu-reference-node-uid string
    	operator-pinned local Node UID
  -gpu-reference-resource string
    	one allowlisted GPU resource name
  -gpu-reference-socket string
    	local kubelet PodResources Unix socket
  -gpu-reference-token-file string
    	separate scoped ServiceAccount token file
  -gpu-resources string
    	comma-separated explicit extended resource names
  -kube-api string
    	Kubernetes HTTPS origin
  -kube-ca string
    	Kubernetes CA file
  -kube-token-file string
    	rotatable read-only ServiceAccount token file
  -project string
    	trusted project ID
  -tenant string
    	trusted tenant ID
  -tls-cert string
    	TLS certificate file
  -tls-key string
    	TLS private key file
  -ui-enable
    	explicitly enable local read-only Live browser UI
  -version
    	print build identity and exit (standalone flag)
```

### Inputs

This process reads no environment variables. Secret material is read from files, never from a command-line password.

A run that is not help or standalone version always opens `-admin-bcrypt-file`. That file must be a regular file of at most 256 bytes. The process then builds the session origin as `https://` plus `-addr`. `-addr` must be `127.0.0.1` with an explicit port from 1 through 65535. `-tls-cert` and `-tls-key` are required for that origin to match the certificate. `-check-config` and `-check-node-source` are mutually exclusive. `-check-config` does not bind a listener and does not call Kubernetes. `-check-node-source` reads the configured Node inventory and logs `physical_gpu_verified=false`.

`-gpu-reference-enable` and its related flags are read only when building the optional Linux GPU-reference reader. They do not allocate devices.

### Exit behavior

| Code | When the process records it |
| --- | --- |
| 0 | Help, standalone version, a successful `-check-config` or `-check-node-source`, or a clean shutdown after interrupt or `SIGTERM` |
| 1 | Unreadable bcrypt verifier, invalid configuration, Node-source read failure, or listener error |
| 2 | Positional arguments, version that is not standalone, both preflight flags, or an unknown flag |

## compute-control-panel

**Audience:** operators.

With no arguments, `compute-control-panel` starts the metadata and health listener. Domain API writes are not admitted until a durable store and an authorization boundary are integrated. The process does not mount workload, provider, host-session, or receipt handlers. The listener defaults to `127.0.0.1:8080`. The one-shot modes below exit without listening. GPU observation compares local or Kubernetes observations. It does not claim physical GPU readiness and it does not write DRA state.

`-h` and `--help` print the usage text below and exit 0. `-version` and `--version` must be the only argument. They print the version line and exit 0.

### Flags

These names are not a Go flag set. The process accepts one command token, and `--html` only as the second token of a GPU observation command.

| Flag | What the help text says |
| --- | --- |
| `--check-pool-database` | validates candidate Pool database credentials and exits without listening |
| `--html` | private, offline report for any GPU observation command (JSON remains the default) |
| `--observe-node-gpu` | adds namespace-scoped kubelet references in the same Node identity bracket (Linux only) |
| `--observe-node-nvidia` | adds a pinned Kubernetes Node API check; never starts a listener |
| `--observe-nvidia` | compares local NVML and nvidia-smi observations without listening |
| `--version` | standalone version request in the usage line |

### Help output

```text
Usage: compute-control-panel [--version | --check-pool-database | --observe-nvidia | --observe-node-nvidia | --observe-node-gpu]
With no arguments, start the metadata/health listener.
--check-pool-database validates candidate Pool database credentials and exits without listening.
Configure CCP_POOL_IDENTITY_DSN_FILE, CCP_POOL_READER_DSN_FILE, CCP_POOL_IDENTITY_LOGIN,
CCP_POOL_READER_LOGIN, CCP_POOL_DATABASE and CCP_POOL_HOST_ROUTES (required or not-required).
--observe-nvidia compares local NVML and nvidia-smi observations without listening.
Append --html to any GPU observation command for a private, offline report (JSON remains the default).
Configure CCP_NVML_PROBE, CCP_NVIDIA_SMI and independently recorded CCP_EXPECTED_GPU_UUIDS.
--observe-node-nvidia adds a pinned Kubernetes Node API check; never starts a listener.
Also configure CCP_GPU_API_SERVER, CCP_GPU_API_CA_FILE, CCP_GPU_API_TOKEN_FILE, CCP_GPU_NODE_NAME and CCP_GPU_NODE_UID.
--observe-node-gpu adds namespace-scoped kubelet references in the same Node identity bracket (Linux only).
Also configure CCP_GPU_NAMESPACE and CCP_GPU_PODRESOURCES_SOCKET.
```

### Inputs

| Mode | Environment variables the process reads |
| --- | --- |
| No arguments | `LISTEN_ADDR`. Empty means `127.0.0.1:8080`. |
| `--check-pool-database` | `CCP_POOL_IDENTITY_DSN_FILE`, `CCP_POOL_READER_DSN_FILE`, `CCP_POOL_IDENTITY_LOGIN`, `CCP_POOL_READER_LOGIN`, `CCP_POOL_DATABASE`, and `CCP_POOL_HOST_ROUTES`. The last value must be `required` or `not-required`. The two logins must differ. Credential files are absolute regular files. PostgreSQL 16 is checked by the preflight. This mode does not provision roles or apply migrations. |
| `--observe-nvidia` | `CCP_NVML_PROBE`, `CCP_NVIDIA_SMI`, and `CCP_EXPECTED_GPU_UUIDS` (whitespace-separated). |
| `--observe-node-nvidia` | The NVIDIA variables, plus `CCP_GPU_API_SERVER`, `CCP_GPU_API_CA_FILE`, `CCP_GPU_API_TOKEN_FILE`, `CCP_GPU_NODE_NAME`, and `CCP_GPU_NODE_UID`. |
| `--observe-node-gpu` | The node-NVIDIA variables, plus `CCP_GPU_NAMESPACE` and `CCP_GPU_PODRESOURCES_SOCKET`. On a non-Linux binary this mode returns a platform failure and does not open a socket. |

### Exit behavior

| Code | When the process records it |
| --- | --- |
| 0 | Help, standalone version, a passing pool preflight or GPU observation, or a clean listener shutdown after interrupt or `SIGTERM` |
| 1 | Pool preflight, GPU observation, or listener error |
| 2 | Any argument list that is not help, standalone version, `--check-pool-database`, or one GPU observation command with an optional `--html` |

## migrate

**Audience:** operators.

`migrate` applies forward-only SQL migrations on PostgreSQL 16 or newer, from `MIGRATIONS_DIR` to `DATABASE_URL`. It does not include the SQL files. Use the `migrations/` directory from the same checkout that built the binary. There is no dry-run and no rollback. Help and version do not validate database connectivity. See the repository README for the disposable-database role statements. Those statements are for a fresh disposable instance, not a shared database.

`-h` and `--help` print the usage text and exit 0. `-version` and `--version` must be the only argument. They print the version line and exit 0. The help text prints the double-dash names.

### Flags

| Flag | Help text |
| --- | --- |
| `--help` | standalone usage request |
| `--version` | standalone version request |

### Help output

```text
Usage: migrate
       migrate --help
       migrate --version

Applies forward-only SQL migrations on PostgreSQL 16 or newer.
Set DATABASE_URL to the PostgreSQL connection string.
MIGRATIONS_DIR defaults to ./migrations.
```

### Inputs

| Name | Read by the process |
| --- | --- |
| `DATABASE_URL` | Required PostgreSQL connection string. Empty exits before opening the database. |
| `MIGRATIONS_DIR` | Directory of SQL files. Empty means `migrations`, relative to the working directory. The help text names that default `./migrations`. A missing directory, or one without SQL migrations, fails before contacting PostgreSQL. |

The process reads no flags other than the standalone help and version tokens.

### Exit behavior

| Code | When the process records it |
| --- | --- |
| 0 | Help, version, or migrations applied (including a second run that applies none) |
| 1 | Failure to load migrations, an empty migration directory, a database open error, or an apply error |
| 2 | Any argument list other than standalone help or version, or a missing `DATABASE_URL` |

## kueue-observe

**Audience:** operators.

`kueue-observe` performs a one-shot, read-only observation of a known, UID-pinned Kubernetes Job from inside a Pod with mounted ServiceAccount files. It never creates, patches, deletes, or schedules Kubernetes resources, and it never creates a Workload CR. Successful output is one JSON object on stdout. In-cluster execution was not verified.

`-h` and `--help` print the usage text on stdout and exit 0. The flag set uses `ContinueOnError`, so an unknown flag is an error string rather than a flag-package exit 2. `-version` and `--version` before `--` print the version line and exit 0, including when other arguments are present.

### Flags

| Flag | Help text |
| --- | --- |
| `-ca` | mounted Kubernetes API CA path (default `/var/run/secrets/kubernetes.io/serviceaccount/ca.crt`) |
| `-generation` | expected desired generation |
| `-job` | existing Kubernetes Job name |
| `-namespace` | authorized Kubernetes namespace |
| `-tenant` | expected CCP tenant ID |
| `-token` | mounted ServiceAccount token path (default `/var/run/secrets/kubernetes.io/serviceaccount/token`) |
| `-uid` | immutable expected Kubernetes Job UID |
| `-version` | print version and exit |
| `-workload` | expected CCP Workload ID |

### Help output

```text
Usage: kueue-observe [flags]
Inspect an existing, UID-pinned Kubernetes Job (read-only).
Set KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT_HTTPS when running an observation.
  -ca string
    	mounted Kubernetes API CA path (default "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt")
  -generation uint
    	expected desired generation
  -job string
    	existing Kubernetes Job name
  -namespace string
    	authorized Kubernetes namespace
  -tenant string
    	expected CCP tenant ID
  -token string
    	mounted ServiceAccount token path (default "/var/run/secrets/kubernetes.io/serviceaccount/token")
  -uid string
    	immutable expected Kubernetes Job UID
  -version
    	print version and exit
  -workload string
    	expected CCP Workload ID
```

### Inputs

An observation reads `KUBERNETES_SERVICE_HOST` and `KUBERNETES_SERVICE_PORT_HTTPS`, then builds `https://` plus that host and port. The port must be an integer from 1 through 65535. The host must not contain `/`, `?`, `@`, `#`, or `\`.

Every identity and credential-path flag is required: `-tenant`, `-workload`, `-namespace`, `-job`, `-uid`, `-ca`, and `-token` must be non-empty and must not contain surrounding spaces. `-generation` must be positive. Positional arguments are rejected. The read has a 60-second timeout. The process does not read any other environment variables.

### Exit behavior

| Code | When the process records it |
| --- | --- |
| 0 | Help, version, or a JSON observation written to stdout |
| 1 | Unknown flag, extra arguments, missing identity, invalid Kubernetes service host or port, credential or reader error, or a read error. The line is `kueue-observe: read-only observation failed:` plus the error |

## kueue-provider-smoke

**Audience:** CI and test only.

`kueue-provider-smoke` is a disposable-kind-only executable that invokes the Kueue job adapter against kube-apiserver with a scoped ServiceAccount. With no arguments it uses an explicit private in-memory binding store. That store is the test fake, not the in-cluster constructor. Durable phases use PostgreSQL binding stores as separate processes. The disposable database login for those phases is still a superuser, and `NewServiceAccountKueueJobAdapter` would refuse it. The admission path calls `NewQueuedServiceAccountKueueJobAdapter`, which requires the `ccp_kueue_job_binding` login and refuses that superuser.

This binary must never be used to infer production GPU readiness, quota release, or Allocation RELEASED. It does not run a scheduler, does not write DRA driver state, does not mount a production HTTP listener, and does not create Workload CRs. Commands that reach the adapter may post test Jobs in the namespace `ccp-kueue-smoke`. Journal, relist, and preemption phases may also insert disposable PostgreSQL provider and domain workload rows. Those rows are not Kubernetes Workload custom resources. Admission `inspect dra` reads DRA claims and stores a pre-delete snapshot in the disposable binding database. That snapshot is not a driver write.

This binary does not register a flag set and does not print a usage page. `-h`, `--help`, `-version`, and `--version` are unknown commands and exit 1.

### Flags

No flags are registered. Running the help switches prints `kueue-provider-smoke: unknown kueue-provider-smoke command` and exits 1.

### Commands

The first argument selects a command. Any other first token is passed to the durable parser and exits 1 with `unknown kueue-provider-smoke command`. There is no help command.

| Invocation | Accepted by the parser |
| --- | --- |
| _(no arguments)_ | In-memory binding lifecycle. The 90-second deadline also observes interrupt and `SIGTERM`. |
| `queued` | Further arguments are ignored. 60-second deadline. In-memory queued writer. |
| `journal create --hold` | Required phase list: `create --hold`, `recover`, `delete --hold`, `recover-delete`, `successor --hold`, `recover-successor`, `fail-closed`. |
| `journal recover` | Same list. |
| `journal delete --hold` | Same list. |
| `journal recover-delete` | Same list. |
| `journal successor --hold` | Same list. |
| `journal recover-successor` | Same list. |
| `journal fail-closed` | Same list. |
| `relist record` | Phase list: `record`, `window`, `converge`, `delete --hold`, `recover-delete`, `successor --hold`, `recover-successor`. |
| `relist window` | Same list. |
| `relist converge` | Same list. |
| `relist delete --hold` | Same list. |
| `relist recover-delete` | Same list. |
| `relist successor --hold` | Same list. |
| `relist recover-successor` | Same list. |
| `admission create` | `create`, `delete`, or `inspect` with `create`, `delete`, `placed`, `dra`, or `release`. |
| `admission delete` | Same forms. |
| `admission inspect create` | Same forms. |
| `admission inspect delete` | Same forms. |
| `admission inspect placed` | Same forms. |
| `admission inspect dra` | Same forms. |
| `admission inspect release` | Same forms. |
| `preemption submit-low` | Phase list: `submit-low`, `submit-high`, `delete --hold`, `recover-delete`, `successor --hold`, `recover-successor`. |
| `preemption submit-high` | Same list. |
| `preemption delete --hold` | Same list. |
| `preemption recover-delete` | Same list. |
| `preemption successor --hold` | Same list. |
| `preemption recover-successor` | Same list. |
| `durable create` | Optional `--hold`. Also `delete` with optional `--hold`, `inspect create` or `inspect delete`, `replay create` or `replay delete`, and `fail-closed`. |
| `durable delete` | Same forms. |
| `durable create --hold` | Blocks until the process is killed, after the binding row is written. The driver uses `SIGKILL`, which cannot be handled. |
| `durable delete --hold` | Same hold. |
| `durable inspect create` | Same forms. |
| `durable inspect delete` | Same forms. |
| `durable replay create` | Same forms. |
| `durable replay delete` | Same forms. |
| `durable fail-closed` | Empty or unreachable binding database. Writes a JSON report and still returns an error. |

A missing or unknown phase exits 1 with the parser error. Journal, relist, and preemption print the accepted phase list. Admission and durable print `phase required` or `unknown … phase`.

`--hold` on journal create, delete, and successor, and on relist delete and successor, and on preemption delete and successor, blocks in the same way as durable `--hold`. The parser requires that token for those phases. It is not a flag.FlagSet flag.

### Inputs

Every command that proceeds past argument parsing reads `CCP_DISPOSABLE_KIND_SMOKE`. The value must be `1`. It also reads `POD_NAMESPACE`, which must be `ccp-kueue-smoke`. Without both, the error is `requires disposable kind opt-in and isolated smoke namespace`.

Commands that open the Kubernetes API read `KUBERNETES_SERVICE_HOST` and `KUBERNETES_SERVICE_PORT_HTTPS` with the same host and port checks as `kueue-observe`.

| Name | When the process reads it |
| --- | --- |
| `CCP_KUEUE_SA_CA` | Durable, journal, admission, relist, and preemption credential paths. Empty means `/var/run/secrets/kubernetes.io/serviceaccount/ca.crt`. The no-argument and `queued` commands use that path and do not read this variable. |
| `CCP_KUEUE_SA_TOKEN` | Same phases. Empty means the ServiceAccount `token` file beside the CA. |
| `CCP_KUEUE_BINDING_DSN` | Durable, journal, and admission adapters. Empty fails before the adapter is built (`CCP_KUEUE_BINDING_DSN is empty`), except `fail-closed`, which records that reason and still exits 1. |
| `CCP_KUEUE_JOURNAL_DSN` | Relist and preemption journal database. Empty fails with `CCP_KUEUE_JOURNAL_DSN is empty`. It must not equal the binding DSN. |
| `CCP_KUEUE_SMOKE_TARGET_NAME` | Durable `fail-closed` when the binding DSN is non-empty, together with the UID below. |
| `CCP_KUEUE_SMOKE_TARGET_UID` | Same fail-closed delete attempt. |
| `CCP_KUEUE_RELIST_RESTART` | Relist `window`. The value `1` is recorded as a controller restart. Other values are not a restart. |
| `CCP_KUEUE_RELIST_PRIOR` | Relist `converge`. A file path. Empty fails with `recorded observation file is missing`. |
| `CCP_KUEUE_PREEMPTION_PRIOR` | Preemption `submit-high`. A file path. Empty fails with `admitted projection file is missing`. |
| `CCP_KUEUE_DRA_TEMPLATE` | Admission adapter, when non-empty, and the DRA and release inspect queries. |
| `CCP_KUEUE_DRA_CLAIM` | Admission `inspect dra` and `inspect release`. |
| `CCP_KUEUE_DRA_CLAIM_UID` | Same DRA and release inspects. |
| `CCP_KUEUE_DRA_DRIVER` | Admission `inspect dra`. |
| `CCP_KUEUE_DRA_POOL` | Admission `inspect dra`. |
| `CCP_KUEUE_DRA_DEVICE` | Admission `inspect dra`. |
| `CCP_KUEUE_LOCAL_QUEUE_UID` | Admission `inspect dra` and `inspect release`. |
| `CCP_KUEUE_CLUSTER_QUEUE_UID` | Same DRA and release inspects. |
| `CCP_KUEUE_RELEASE_SEED` | Admission `inspect release`. A file of at most 1 MiB. |
| `CCP_SMOKE_SOURCE_COMMIT` | Admission `inspect dra` and `inspect release`. A lowercase 40-hex checkout revision. It is CI reproducibility metadata, not a signature or physical-GPU evidence. |

The no-argument and `queued` commands do not read a binding DSN. They use the in-memory store and the fixed ServiceAccount files.

### Exit behavior

Any error from a command calls `os.Exit(1)`. There is no exit 2. Fail-closed phases write a JSON report and then return an error, so a fail-closed proof is exit 1. A passing phase writes JSON and exits 0. That JSON sets attested GPU, released, and physical readiness fields to false where the phase records them. Exit 0 is not physical GPU readiness, quota release, or Allocation RELEASED.

## pd-jobset-provider-smoke

**Audience:** CI and test only.

`pd-jobset-provider-smoke` exercises the suspended, admission-gated Prefill and Decode JobSet writer over Kubernetes ServiceAccount HTTPS in a disposable Kind cluster. It is not production authorization, a durable UID journal, or physical GPU readiness evidence. The process has a 45-second deadline and no signal handler. The JSON it prints on success sets `physical_gpu_verified`, `driver_prepared`, `allocation_ready`, `released`, and `cost_final` to false, and `durable_uid_pin_verified` to false.

This binary does not register a flag set and ignores all arguments, including `-h` and `--help`. With no opt-in environment it exits 1; with a valid smoke configuration those arguments do not prevent the JobSet test from running. Do not use them to inspect help in an opted-in environment. It does not schedule, does not write DRA driver state, does not mount a production HTTP listener, and does not create Workload CRs. A successful run posts a test JobSet in the namespace `ccp-pd-paired-smoke` through the test-only adapter. That post is not production admission.

### Flags

No flags are registered.

### Inputs

| Name | Required value the process reads |
| --- | --- |
| `CCP_DISPOSABLE_KIND_SMOKE` | `1` |
| `POD_NAMESPACE` | `ccp-pd-paired-smoke` |
| `KUBERNETES_SERVICE_HOST` | Non-empty host without `/`, `\`, `?`, `@`, `#`, or a space |
| `KUBERNETES_SERVICE_PORT_HTTPS` | Non-empty port without those characters |

The CA and token paths are fixed at `/var/run/secrets/kubernetes.io/serviceaccount/ca.crt` and `token`. The process reads no other environment variables. If the opt-in or namespace does not match, the error is `disposable JobSet cluster and namespace opt-in required`.

### Exit behavior

| Code | When the process records it |
| --- | --- |
| 0 | The disposable JobSet checks passed and JSON was written to stdout |
| 1 | Any error. Stderr is `FAIL: PD JobSet actual-controller provider writer:` plus the error |

Exit 0 does not claim physical GPU readiness, driver preparation, allocation readiness, release, or cost finality.
