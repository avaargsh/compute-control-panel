# Troubleshooting local install and run

Compute Control Panel on `main` is pre-release. The steps below are for a local checkout, a local Docker Engine, or an extracted native Linux candidate bundle. They do not establish physical GPU readiness or production readiness. The synthetic Demo, the Docker image, the opt-in Live Console, `migrate`, and the candidate bundle do not mount a production HTTP API and do not schedule work.

Each entry has a Symptom, a Cause, and a Fix. A fenced `text` block under Symptom is repository-owned text copied from `cmd/`, `internal/`, or `scripts/`. The process may print a longer line around that text:

- Commands that use `log/slog` prefix the message with a date, a time, and `ERROR`. Attribute values follow the message, as in `error="..."`.
- `go run` prints `exit status` and the exit code on the next line. A compiled `bin/` binary does not.
- PostgreSQL driver text, Docker client text, and the Go toolchain's own version error are described in Cause when this tree was run. They are not in the `text` block, because they are not literals in those directories.

Run the commands from the repository root unless an entry says otherwise. `make` sets `GOTOOLCHAIN=local` and does not download a toolchain.

## Environment

### Installed Go is older than go.mod

#### Symptom

This repository does not print a distinctive error for this case. `go run`, `make demo`, `make build`, and `make package` stop inside the `go` command before `ccp-demo` or `migrate` starts.

#### Cause

`go.mod` declares `go 1.27.0`. The Makefile exports `GOTOOLCHAIN=local`, and `scripts/package-candidate.sh` does the same, so an older `go` on `PATH` is not replaced automatically. GitHub Go validation installs Go 1.27.4.

#### Fix

```bash
go version
```

Install Go 1.27.0 or newer (the validation workflow uses 1.27.4), then repeat the command that failed.

### SOURCE_DATE_EPOCH is not a Unix second count

#### Symptom

`make build`, `make package`, and the Docker image build run `scripts/build-date.sh`. A non-numeric value prints:

```text
SOURCE_DATE_EPOCH must be a non-negative integer (Unix seconds).
```

#### Cause

The script accepts only an empty value or decimal Unix seconds. An empty value uses the current UTC time.

#### Fix

Unset it, or set a decimal Unix time, then rebuild:

```bash
unset SOURCE_DATE_EPOCH
make build
```

### Docker Engine is not running

#### Symptom

This repository does not print a distinctive error for this case. `docker build` and `docker run` fail in the Docker client before `ccp-demo` or PostgreSQL starts. No script under `scripts/` prints its own "Docker is not running" line for the Demo or the local PostgreSQL procedure.

#### Cause

The [Docker Demo](docker-demo.md) and the [local PostgreSQL validation](LOCAL-POSTGRES-VALIDATION.md) call the `docker` client directly.

#### Fix

Start Docker Engine on this machine, then repeat the `docker` command from the guide you were following.

## Synthetic Demo (`make demo` and `ccp-demo`)

`make demo` runs `go run ./cmd/ccp-demo -addr 127.0.0.1:8081`. The same checks apply to `bin/ccp-demo`. Extra positional arguments do not print an error. A startup failure logs `CCP Demo stopped` and exits 1.

### Listen address is not 127.0.0.1

#### Symptom

```text
CCP Demo stopped
demo preview must bind explicitly to 127.0.0.1
```

#### Cause

`-addr` must be `127.0.0.1` plus a port. An empty value, `0.0.0.0`, `localhost`, `[::]`, and LAN addresses take this path. The process does not listen on other interfaces.

#### Fix

```bash
go run ./cmd/ccp-demo -addr 127.0.0.1:8081
```

`make demo` passes that same `-addr`. Open `http://127.0.0.1:8081` on this machine.

### Listen port is not an integer from 0 through 65535

#### Symptom

```text
demo preview listen port is invalid
```

#### Cause

The port text must be a base-10 integer from 0 through 65535. Port 0 asks the operating system for a free port. The startup line then prints the chosen address.

#### Fix

```bash
go run ./cmd/ccp-demo -addr 127.0.0.1:18081
```

### 127.0.0.1:8081 is already in use

#### Symptom

The `error` value on `CCP Demo stopped` is the listen error. For the default port that string is:

```text
CCP Demo stopped
listen tcp 127.0.0.1:8081: bind: address already in use
```

#### Cause

The flag default and `make demo` both use `127.0.0.1:8081`.

#### Fix

Stop the other listener, or pick another loopback port and open that same port:

```bash
go run ./cmd/ccp-demo -addr 127.0.0.1:18081
```

### A version flag is present, so the process does not listen

#### Symptom

This repository does not print a distinctive error for this case. If `-version` or `--version` appears before `--`, the process prints its version line and returns without binding a port.

#### Cause

`ccp-demo` treats either version flag as a request to print the build identity and exit, including when `-addr` is also present.

#### Fix

Run the server without a version flag:

```bash
go run ./cmd/ccp-demo -addr 127.0.0.1:8081
```

To print the identity only:

```bash
go run ./cmd/ccp-demo --version
```

### The observations request has a query string

#### Symptom

`GET /api/v1/observations` with any query string, including a bare `?`, returns HTTP 400 and this body:

```text
Query parameters are not supported in Demo mode
```

`GET /api/v1/workloads` returns HTTP 404. This process does not print a custom body for that route.

#### Cause

The Demo handler rejects query parameters. It does not mount workload, provider, host-session, or receipt handlers.

#### Fix

```bash
curl -fsS http://127.0.0.1:8081/api/v1/observations
```

### The observations response is an error body

#### Symptom

A failure inside the synthetic snapshot returns one of these bodies:

```text
Demo data source is unavailable
Demo clock is unavailable
Invalid Demo provenance
Invalid Demo observation
```

#### Cause

The handler refuses a snapshot whose mode is not the Demo mode, a zero clock, or an item whose tenant, project, source, or evidence does not match the in-memory Demo reader.

#### Fix

Stop using that response. A usable body has `"data_mode":"demo"` and every item `"source":"synthetic/demo"`. Restart the Demo from this checkout:

```bash
go run ./cmd/ccp-demo -addr 127.0.0.1:8081
```

## Docker Demo

The image entrypoint is `/usr/local/bin/ccp-demo` with `-addr 127.0.0.1:8081`. It is the same process as the section above. Build and run commands are in [docker-demo.md](docker-demo.md). The image has no shell. Read failures with `docker logs`.

### The container is passed a non-loopback address

#### Symptom

```text
CCP Demo stopped
demo preview must bind explicitly to 127.0.0.1
```

#### Cause

Arguments after the image name are passed to `ccp-demo`. `-addr 0.0.0.0:8081` hits the same loopback check as a local process. Publishing a port with `-p` does not change that check.

#### Fix

```bash
docker run -d --name ccp-demo --network host ccp-demo:local -addr 127.0.0.1:8081
```

Open `http://127.0.0.1:8081` on the machine that runs the Docker daemon.

### Host port 8081 is already in use

#### Symptom

```text
listen tcp 127.0.0.1:8081: bind: address already in use
```

#### Cause

`--network host` binds the host's `127.0.0.1:8081`. Docker can keep a stopped container after the process exits.

#### Fix

Remove the failed container if it is the one you just started, then use another loopback port for start, probe, and the browser:

```bash
docker rm ccp-demo
docker run -d --name ccp-demo --network host ccp-demo:local -addr 127.0.0.1:18081
curl -fsS --retry 10 --retry-connrefused --retry-delay 1 --max-time 2 \
  http://127.0.0.1:18081/api/v1/observations
```

### The image build revision is not `unknown` or a full SHA

#### Symptom

This repository's Go, shell, and Python sources do not contain this message. The `Dockerfile` build step prints `invalid CCP_SOURCE_REVISION` and exits 1 when the build argument is set to anything other than `unknown` or 40 lowercase hexadecimal characters.

#### Cause

`CCP_SOURCE_REVISION` defaults to `unknown`. A non-empty invalid value fails the build before the binaries are copied into the runtime image.

#### Fix

Omit the build argument, or pass the checkout's full HEAD:

```bash
docker build -t ccp-demo:local --build-arg "CCP_SOURCE_REVISION=$(git rev-parse HEAD)" .
```

Confirm the embedded identity without using the network:

```bash
docker run --rm --network none ccp-demo:local --version
```

### A published port does not reach the Demo

#### Symptom

`ccp-demo` still logs its startup line. That line is success, not a bind failure:

```text
CCP Demo — synthetic observations only
```

#### Cause

The process binds `127.0.0.1` inside the container. Docker port publishing delivers connections to a non-loopback interface, where nothing in this image listens. `--network host` on a local Linux Docker Engine binds the host loopback instead. Rootless Docker and Docker Desktop are outside what [docker-demo.md](docker-demo.md) verifies.

#### Fix

Use `--network host` as in that guide, and open `http://127.0.0.1:8081` on the Docker daemon's machine. Do not add `-p`.

```bash
docker run -d --name ccp-demo --network host ccp-demo:local
```

## Live Console (`cmd/ccp-console`)

The opt-in binary is separate from the Demo. Its default `-addr` is `127.0.0.1:8443`. Supply flags only. The procedure and credential files are in [LIVE-CONSOLE-LOCAL-QUICKSTART.md](../product/LIVE-CONSOLE-LOCAL-QUICKSTART.md). A failed startup logs the message below and exits non-zero. These checks do not show physical GPU readiness.

Build it from a source checkout with:

```bash
make build
```

### Positional arguments

#### Symptom

```text
console does not accept positional arguments
```

The process exits 2.

#### Cause

`flag.Args` must be empty. Options belong on flags.

#### Fix

Put every option on a flag. This is the quickstart launch, with `-check-config` added so it validates files and exits without listening or calling Kubernetes:

```bash
go run ./cmd/ccp-console \
  -addr "127.0.0.1:8443" \
  -tls-cert "$work/console.crt" \
  -tls-key "$work/console.key" \
  -admin-user admin \
  -admin-bcrypt-file "$work/admin.bcrypt" \
  -tenant "tenant-a" \
  -project "project-a" \
  -cluster "cluster-a" \
  -kube-api "$KUBE_API" \
  -kube-ca "$KUBE_CA" \
  -kube-token-file "$KUBE_TOKEN_FILE" \
  -gpu-resources "nvidia.com/gpu" \
  -check-config
```

Replace the example tenant, project, cluster, API, CA, and token with the administrator-approved values from the quickstart. A valid check logs `console local configuration valid (no listener or Kubernetes request)`.

### The version flag is combined with other arguments

#### Symptom

```text
console version requires a standalone -version or --version
```

The process exits 2.

#### Cause

`-version` and `--version` are accepted only as the single argument.

#### Fix

```bash
go run ./cmd/ccp-console --version
```

```bash
go run ./cmd/ccp-console -version
```

### Both preflight flags are set

#### Symptom

```text
console -check-config and -check-node-source are mutually exclusive
```

The process exits 2.

#### Cause

`-check-config` stops after local file checks. `-check-node-source` performs the read-only Node list after those same checks. The command accepts one of them.

#### Fix

Use the launch flags above with only `-check-config`, or only:

```bash
go run ./cmd/ccp-console -check-node-source
```

`-check-node-source` still needs the same certificate, bcrypt, scope, and Kubernetes flags as the launch command. Add it in place of `-check-config`, not beside it.

### The bcrypt verifier file is rejected

#### Symptom

```text
console bcrypt verifier unavailable
```

The process exits 1. This check runs before the listen and before Kubernetes.

#### Cause

`-admin-bcrypt-file` must be a regular file of at most 256 bytes. A missing path, a directory, or a larger file returns this sentence. The log does not include the path or the file contents.

#### Fix

Recreate the verifier in a private directory. `htpasswd` prompts for the password:

```bash
umask 077
work="$(mktemp -d)"
htpasswd -n -B -C 12 admin | cut -d: -f2- > "$work/admin.bcrypt"
chmod 600 "$work/admin.bcrypt"
```

A file that passes this size check can still fail later with the bcrypt cost error in the TLS and identity section.

### Listen address or port is rejected

#### Symptom

```text
console stopped
console must bind explicitly to 127.0.0.1
console requires an explicit valid port
```

`-check-config` and `-check-node-source` log the same sentences under `console configuration invalid` and do not listen.

#### Cause

The host must be exactly `127.0.0.1`. The port must be an integer from 1 through 65535 with no leading zeros. Port 0 is rejected.

#### Fix

```bash
go run ./cmd/ccp-console -addr "127.0.0.1:8443" -check-config
```

Use the full launch flags from the positional-arguments entry. The `-addr` value is also the HTTPS origin the certificate and browser must use.

### 127.0.0.1:8443 is already in use

#### Symptom

`net.Listen` returns the operating-system bind error. This repository does not hard-code the Console port into that sentence. The log message and the shared bind text are:

```text
console stopped
bind: address already in use
```

`-check-config` does not try to bind, so it will not report a busy port.

#### Cause

The `-addr` default is `127.0.0.1:8443`.

#### Fix

Free that port, or repeat the launch flags with another loopback port from 1 through 65535:

```bash
go run ./cmd/ccp-console -addr "127.0.0.1:18443"
```

After the port binds, the log contains `console HTTPS listener bound` and the URL. Then run the quickstart's authenticated `curl` against that same URL.

### TLS certificate or key is rejected

#### Symptom

Startup and `-check-config` log `console configuration invalid` or `console stopped` with one of:

```text
console configuration invalid
console requires explicit TLS certificate, key and matching HTTPS origin
console TLS credentials unavailable
console TLS certificate is invalid
console TLS certificate is not valid for
; include this IP in the subject alternative names
console TLS certificate is outside its validity period
console TLS certificate is not valid for digital signatures
console TLS certificate is not valid for server authentication
console admin bcrypt verifier is missing or has insufficient cost
console auth requires explicit identity, scope, clock, session expiry and reader
```

The certificate host sentence is printed as one error. The source builds it from `console TLS certificate is not valid for `, the constant `127.0.0.1`, and `; include this IP in the subject alternative names`.

#### Cause

`-tls-cert` and `-tls-key` must be a matching pair whose leaf verifies as `127.0.0.1`, is inside its validity window, allows digital signatures, and allows server authentication when an extended key usage is present. The command builds the HTTPS origin as `https://` plus the `-addr` value, and it copies `-tenant` and `-project` into both the session and the inventory. Those constructed values are what the origin and scope checks see, so the flags do not produce a separate origin or scope sentence. `-admin-user`, `-tenant`, and `-project` must be non-blank, and the bcrypt hash must meet the default cost.

#### Fix

Create the one-day loopback certificate from the quickstart, then rerun `-check-config`:

```bash
openssl req -x509 -newkey rsa:3072 -sha256 -nodes -days 1 \
  -keyout "$work/console.key" -out "$work/console.crt" \
  -subj "/CN=CCP loopback-only development" \
  -addext "subjectAltName=IP:127.0.0.1" \
  -addext "extendedKeyUsage=serverAuth" \
  -addext "keyUsage=digitalSignature"
chmod 600 "$work/console.key" "$work/console.crt"
```

Keep `-addr` and the browser origin on that same `127.0.0.1` port. To serve the embedded UI, add `-ui-enable` to the launch command. GET `/` stays 404 until that flag is set.

```bash
go run ./cmd/ccp-console -ui-enable
```

### Local Kubernetes settings are rejected

#### Symptom

```text
Kubernetes API server must be an exact HTTPS origin
Kubernetes reader requires cluster scope, credentials, TTL and GPU resource names
invalid or duplicate GPU extended resource name
Kubernetes CA file must be a readable regular file
Kubernetes CA file cannot be read
Kubernetes CA file contains no valid PEM certificates
Kubernetes token file must be a readable regular file containing one nonempty token
Kubernetes client credentials are unavailable
observation source credentials unavailable
```

Credential failures also include `Kubernetes client credentials are unavailable` and `observation source credentials unavailable` because those sentinels are wrapped into the file error. The token sentence continues with the 8192-byte limit. The log does not print the token or the CA bytes.

#### Cause

`-kube-api` must be an `https` origin with a host and no user, query, or fragment. `-cluster`, `-tenant`, and `-project` must be non-blank. `-gpu-resources` is a comma-separated list of one to sixteen extended resource names. An empty value is split into one blank name and fails as `invalid or duplicate GPU extended resource name`. More than sixteen names fails as `Kubernetes reader requires cluster scope, credentials, TTL and GPU resource names`. `-kube-ca` must be a regular PEM file. `-kube-token-file` must be a regular file of at most 8192 bytes containing one nonempty printable token. The quickstart's projected token symlink is accepted. The command sets the API timeout to 3 seconds. There is no flag for that timeout.

#### Fix

Point the flags at the administrator-provisioned CA and token files, then rerun the launch command with `-check-config`. Use at least one explicit resource name:

```bash
go run ./cmd/ccp-console -gpu-resources "nvidia.com/gpu" -check-config
```

### Node-source preflight fails

#### Symptom

Local configuration errors stay on `console configuration invalid`. After that check passes, a failed Node read logs:

```text
console Node source read failed
SOURCE_CREDENTIALS
SOURCE_AUTHENTICATION
SOURCE_PERMISSION
SOURCE_UNAVAILABLE
SOURCE_INVALID
```

The process exits 1. `reason_code` is one of those five values. An empty classification is logged as `SOURCE_INVALID`.

#### Cause

`-check-node-source` lists Nodes with the configured CA and token. It does not bind the Console port. The reader maps transport and HTTP failures onto those reason codes. The log does not include the upstream body.

These wrapped reader errors are what the credential, authentication, permission, and availability codes stand for:

```text
observation source credentials unavailable
observation source authentication failed
observation source read permission denied
observation source unavailable
observation source evidence invalid
Kubernetes API authentication failed
Kubernetes API inventory read permission denied
Kubernetes API inventory unavailable
Kubernetes API returned invalid node inventory
```

#### Fix

Correct the CA, token, API origin, or the list-only Node RBAC from the quickstart, then repeat the same launch flags with `-check-node-source`. A successful line contains `console Node source read verified (no listener)` and `physical_gpu_verified=false`. Zero GPU reports is an empty read, not a physical GPU count.

### Login is rejected

#### Symptom

The HTTPS handler returns one of these bodies:

```text
HTTPS origin required
same-origin HTTPS request required
invalid login request
invalid credentials
login temporarily rate limited
login unavailable
authentication required
CSRF token required
```

#### Cause

Requests must be TLS and the `Host` must match the configured origin. Login JSON must be a small object for the configured username. A wrong password is `invalid credentials`. After five failed logins, the next attempt within one minute returns `login temporarily rate limited`. Logout requires the session cookie, the configured origin, and the CSRF header from the session response.

#### Fix

Follow section 4 of the quickstart: `curl` with `--cacert` pointing at the Console certificate, `Origin` set to `https://` plus the `-addr` value, and the private login file. Do not use `curl -k`. After five failures, wait for the one-minute window before trying the password again.

### An authenticated read fails or is too large

#### Symptom

The observations response uses these codes and this message:

```text
OBSERVATION_SOURCE_FAILED
OBSERVATION_TOO_LARGE
The observation source cannot be verified
Query parameters are not supported
```

A source failure can also include `reason_code` set to one of `SOURCE_CREDENTIALS`, `SOURCE_AUTHENTICATION`, `SOURCE_PERMISSION`, `SOURCE_UNAVAILABLE`, or `SOURCE_INVALID`.

#### Cause

The Live handler returns HTTP 502 when the Node read fails or when the snapshot exceeds 1,000 records or 1 MiB. Both limits use `OBSERVATION_TOO_LARGE` and return no partial inventory. Query strings are rejected. The embedded page text for these cases lives in `internal/consoleui/assets/app.js`, which is not Go, shell, or Python, so those browser sentences are not pinned here. The page selects its guidance from `reason_code`.

#### Fix

Rerun `-check-node-source` with the same launch flags. If the preflight succeeds and the browser reports the size limit, narrow `-gpu-resources` to the names required for the read:

```bash
go run ./cmd/ccp-console -gpu-resources "nvidia.com/gpu"
```

### Optional GPU reference settings are rejected

#### Symptom

```text
GPU reference configuration requires explicit opt-in
GPU reference configuration requires complete fixed scope and local source
GPU reference resource must be in the inventory allowlist
GPU reference socket requires a clean absolute path
GPU reference endpoint must be a filesystem socket
inventory credential file unavailable
GPU reference requires a separate regular credential file
GPU reference source requires Linux
```

#### Cause

Any GPU-reference flag without `-gpu-reference-enable` is rejected. With the switch on, every reference flag must be set, the resource must also be in `-gpu-resources`, the socket path must be a clean absolute filesystem socket, and the reference token must be a different regular file from `-kube-token-file`. The non-Linux build returns `GPU reference source requires Linux`.

#### Fix

Leave the flags unset until you intend to enable the route. When you do, append them to the launch command:

```bash
go run ./cmd/ccp-console \
  -gpu-reference-enable \
  -gpu-reference-node "$GPU_REFERENCE_NODE" \
  -gpu-reference-node-uid "$GPU_REFERENCE_NODE_UID" \
  -gpu-reference-namespace "$GPU_REFERENCE_NAMESPACE" \
  -gpu-reference-resource "$GPU_REFERENCE_RESOURCE" \
  -gpu-reference-token-file "$GPU_REFERENCE_TOKEN_FILE" \
  -gpu-reference-socket /var/lib/kubelet/pod-resources/kubelet.sock
```

`-gpu-reference-resource` must be one of the `-gpu-resources` names. With the route disabled, `/api/v1/gpu-references` returns HTTP 404.

## migrate

`go run ./cmd/migrate` and `bin/migrate` take no connection flags. `DATABASE_URL` is required. `MIGRATIONS_DIR` defaults to `./migrations` relative to the current directory. There is no dry-run and no down migration. Each file commits in its own transaction. A later failure leaves earlier versions committed.

The [local PostgreSQL validation](LOCAL-POSTGRES-VALIDATION.md) procedure is the supported way to reproduce the validation workflow's database steps on a disposable server.

### DATABASE_URL is unset

#### Symptom

```text
DATABASE_URL is required
```

The process exits 2. `go run` then prints `exit status 2`.

#### Cause

The variable is missing or empty. This check happens before the migration directory is opened.

#### Fix

For the disposable validation database only:

```bash
export GOTOOLCHAIN=local
export DATABASE_URL='postgres://postgres:compute-ci@127.0.0.1:5432/postgres?sslmode=disable'
go run ./cmd/migrate
```

Unset `DATABASE_URL` when you are finished. Do not point this URL at a shared database. The password above is the throwaway value already published in the validation workflow.

### Arguments are not standalone help or version

#### Symptom

```text
migrate does not accept arguments other than standalone help or version.
```

Usage is printed to stderr and the process exits 2. `DATABASE_URL` is not read.

#### Cause

The only accepted arguments are a single `-h`, `--help`, `-version`, or `--version`. Any other argument, including a second flag, is rejected.

#### Fix

```bash
go run ./cmd/migrate --help
go run ./cmd/migrate -h
go run ./cmd/migrate --version
go run ./cmd/migrate -version
```

Apply migrations with no arguments:

```bash
go run ./cmd/migrate
```

### Migration files cannot be loaded

#### Symptom

```text
load migrations
no SQL migrations found
invalid migration file name
migration versions must be contiguous from 0001
```

The process exits 1. A directory that does not exist is reported as `load migrations`. On this Linux tree the driver-independent error value was `open .: no such file or directory`. That operating-system sentence is not a string in `cmd/`, `internal/`, or `scripts/`.

#### Cause

`Load` reads top-level `NNNN_name.sql` files whose names match four digits, an underscore, and lowercase letters, digits, or underscores. Versions must be 0001, 0002, and so on with no gaps. An empty directory, or a directory whose only files are not `.sql`, logs `no SQL migrations found` and does not open the database. A stray `.sql` file logs `invalid migration file name`.

#### Fix

Run from the repository root and leave `MIGRATIONS_DIR` unset:

```bash
unset MIGRATIONS_DIR
go run ./cmd/migrate
```

For an extracted bundle, set `MIGRATIONS_DIR` to that bundle's `migrations` directory and run `bin/migrate` from the bundle, as in [CANDIDATE-BUNDLE.md](CANDIDATE-BUNDLE.md). Do not add, rename, or edit numbered SQL files to make the loader succeed.

### The driver rejects the DSN or cannot connect

#### Symptom

```text
apply migrations
open database
```

#### Cause

`sql.Open` failures log `open database`. The pgx driver registered by this command parses and dials on the first query, so a bad string and a refused connection were observed on this tree as `apply migrations` with `applied=[]`, not as `open database`.

Observed driver text, which is not a literal under `cmd/`, `internal/`, or `scripts/`:

- `DATABASE_URL=not-a-dsn` produced an error containing `cannot parse` and `failed to parse as keyword/value (invalid keyword/value)`.
- `postgres://postgres:secret@127.0.0.1:1/postgres?sslmode=disable` produced an error beginning `failed to connect to `user=postgres database=postgres`:` and ending in `connect: connection refused`.

A PostgreSQL permission or authentication failure uses this same `apply migrations` log. The server sentence is the driver's `ERROR: ... (SQLSTATE ...)` text. This repository does not replace that sentence with its own permission line. The role-provisioning failures in the next section are the permission errors the numbered SQL actually raises.

#### Fix

Start the disposable server from the validation guide, wait until `pg_isready` reports `127.0.0.1:5432 - accepting connections`, then export the `DATABASE_URL` from the previous entry and run:

```bash
go run ./cmd/migrate
```

Use a PostgreSQL URL. `http://` is not accepted as a connection string.

### The server version, checksum, or a migration statement fails

#### Symptom

```text
apply migrations
read PostgreSQL server version
PostgreSQL 16 or newer is required
applied migration checksum differs from file
applied migration name differs from file
applied migration is missing from source
```

A statement inside a migration file is wrapped so the `error` value contains `apply`, the file name, and the database error. The format string in source is `apply %s: %w`. The version sentence continues with `server_version_num=` and the integer the server returned.

#### Cause

`Apply` requires PostgreSQL 16 or newer (`server_version_num` at least 160000) before it takes the advisory lock. Already-recorded rows must match the file name and SHA-256 checksum. Executing a file that raises an exception rolls that file back and returns the versions already committed by this process.

#### Fix

Use `postgres:16-alpine`, as in the validation guide. Do not edit a file that is already recorded in `schema_migrations`. For a disposable database, remove it and start a new one, then run the role statements and `go run ./cmd/migrate` twice. The second success log is `migrations complete` with an empty `applied` list.

Missing roles are the next section. Checksum or name mismatches on a database you must keep need a DBA review of the ledger. This command has no down migration.

## Native Linux candidate bundle

`make package` runs `scripts/package-candidate.sh`. The archive layout and the verifier are described in [CANDIDATE-BUNDLE.md](CANDIDATE-BUNDLE.md). The archive is an unsigned local preview. `production=false` on a successful package or verify line is expected.

### make package refuses the checkout

#### Symptom

```text
usage: package-candidate.sh [--release VERSION EXPECTED_SHA]
candidate packaging requires a clean source checkout
candidate packaging requires no existing bin/; use make clean first
candidate packaging requires a real dist/ directory
candidate packaging requires a native Linux Go toolchain
candidate bundle already exists; refusing to overwrite
candidate binary identity mismatch:
release requires
```

The identity line continues with the binary name. Release mode also prints `release requires ` and the missing `LICENSE` or `NOTICE` file name.

#### Cause

The packager requires a full 40-character HEAD, a clean work tree, no existing `bin/` path, a real `dist/` directory when `dist` exists, and a native Linux `GOOS`/`GOARCH`. It will not replace an existing `dist/ccp-candidate-...tar.gz` or its `.sha256` file. After the build it runs each binary with `--version` and compares the printed identity with the source revision.

#### Fix

From a clean Linux checkout:

```bash
make clean
make package
```

If `dist/` already contains that archive, leave it and use the existing files. Do not delete an archive you did not build. A dirty tree must be cleaned in git before packaging. Cross-compilation is rejected; run the package on the target Linux architecture.

The five packaged binaries accept a standalone version flag:

```bash
bin/ccp-demo --version
bin/ccp-console --version
bin/compute-control-panel --version
bin/migrate --version
bin/kueue-observe --version
```

### The verifier rejects the archive

#### Symptom

`scripts/verify-candidate.py` prints `candidate_verify` or `release_verify`, then this fragment, then a reason token:

```text
=FAIL reason=
candidate_verify
release_verify
archive_source_mismatch
release_identity_mismatch
invalid_sidecar
archive_checksum_mismatch
destination_exists
unreadable_or_invalid_input
extraction_parent_not_directory
input_not_bounded_regular_file
invalid_manifest
manifest_mismatch
build_identity_mismatch
missing_required_files
unexpected_file
```

The process exits 1. A passing line contains `candidate_verify=PASS` or `release_verify=PASS`, plus `executed=false`, `signature_verified=false`, and `production=false`.

#### Cause

The verifier checks the adjacent `.sha256` file, the archive name, the expected source SHA, and the inner layout. It does not execute binaries. `--extract-to` must be an existing directory, and the destination subdirectory must not already exist. `--expect-version` switches the check to a release archive. Other `reject` reasons in `scripts/verify-candidate.py` use the same `=FAIL reason=` line.

#### Fix

Pass the full source SHA that was packaged, and keep the `.tar.gz` and `.sha256` side by side:

```bash
python3 scripts/verify-candidate.py --expect-source "$revision" --extract-to "$HOME/ccp-previews" "$archive"
```

If the reason is `destination_exists`, choose a new parent directory. Then run the extracted Demo on a free loopback port:

```bash
bin/ccp-demo -addr 127.0.0.1:0
bin/ccp-demo -addr 127.0.0.1:8081
```

### Release packaging rejects the identity

#### Symptom

```text
release identity rejected:
expected VERSION and full trusted source SHA
expected vMAJOR.MINOR.PATCH
expected full lowercase Git SHA
missing HEAD
missing fetched origin/main
missing release tag
HEAD, origin/main, tag and expected source must match
cannot inspect checkout
checkout must be clean
```

#### Cause

`scripts/package-candidate.sh --release` runs `scripts/check-release-identity.sh` before it archives. HEAD, `origin/main`, and the tag must all be the reviewed commit. The work tree must be clean. This local check does not publish a release.

#### Fix

This mode is for a maintainer with a reviewed commit and an existing tag. Fetch `origin/main`, check out that commit, and pass the same SHA and `vMAJOR.MINOR.PATCH` the release record names:

```bash
bash scripts/check-release-identity.sh "$RELEASE_VERSION" "$REVIEWED_MAIN_SHA"
bash scripts/package-candidate.sh --release "$RELEASE_VERSION" "$REVIEWED_MAIN_SHA"
```

A normal local preview uses `make package` without `--release`.

### The report saver refuses the output

#### Symptom

Wrong arguments print the usage line and exit 2. A refused path prints `GPU report save failed:` and exits 1:

```text
Usage: save-gpu-observation.sh {--observe-nvidia|--observe-node-nvidia|--observe-node-gpu} [--html] OUTPUT
GPU report save failed:
output directory unavailable
output directory must be owned by the caller
output directory must not grant group or other access
output already exists; use a new filename
bundle directory unavailable
verified bundle binary unavailable
cannot create private temporary report
collector returned an empty report
cannot publish report without overwriting an existing path
```

#### Cause

The output's parent directory must already exist, be owned by the caller, and grant no group or other permissions. The file name must not exist. The script must live inside a bundle that contains an executable `bin/compute-control-panel`. `--html` is optional and must sit between the mode and the output path.

#### Fix

From the verified bundle root, create a private directory and a new file name:

```bash
mkdir -m 0700 "$HOME/ccp-observations"
scripts/save-gpu-observation.sh --observe-nvidia "$HOME/ccp-observations/observation.json"
```

Set the collector environment from the candidate guide before repeating the command. Do not redirect the binary onto an existing report. If the saver exits 1, read the next section for the collector's `reason_code`.

### A one-shot GPU observation fails

#### Symptom

The binary logs one of these messages, a `reason_code`, and a `hint`:

```text
NVIDIA observation failed
Node NVIDIA observation failed
Scoped Node GPU observation failed
unsupported arguments; use --help
GPU_LOCAL_CONFIG
GPU_PLATFORM_UNSUPPORTED
GPU_SCOPE_CONFIG
GPU_SOCKET_CONFIG
GPU_API_CONFIG
GPU_IDENTITY_BEFORE
GPU_NVML_FAILED
GPU_SMI_FAILED
GPU_INVENTORY_MISMATCH
GPU_PODRESOURCES_FAILED
GPU_IDENTITY_AFTER
GPU_IDENTITY_CONFLICT
GPU_COLLECTION_CANCELLED
GPU_COLLECTION_TIMEOUT
GPU_OBSERVATION_FAILED
check distinct clean absolute executable paths and the independently recorded expected GPU UUID set
scoped Node GPU observation requires Linux
scoped Node GPU observation requires fixed identity and clean absolute socket path
PodResources endpoint is not a filesystem socket
check the configured Kubernetes HTTPS origin, CA and token files
check pinned Node identity, API connectivity and approved read-only scope before collection
check the trusted NVML helper built from this candidate, driver availability and bounded output
check the trusted nvidia-smi executable, driver availability and bounded output
compare the independent expected UUID set and total memory across both collectors; no inventory was published
check the protected local kubelet PodResources socket, root peer and v1 List response
recheck pinned Node identity and approved read-only scope after collection; no partial inventory was published
identity, revision, scope or observation interval was inconsistent; collect again only after checking the binding
collection was cancelled; no complete inventory was published
collection exceeded its bounded time; check the configured sources
observation could not be completed; check the configured sources
```

The process exits 1 and does not write a report to stdout. The raw collector error, UUIDs, and credential paths are not printed.

#### Cause

`--observe-nvidia` compares a local NVML helper and `nvidia-smi` with `CCP_EXPECTED_GPU_UUIDS`. `--observe-node-nvidia` adds a pinned Node GET. `--observe-node-gpu` also reads a local kubelet socket and is Linux-only. `--html` is a second argument, after the mode. Any other argument logs `unsupported arguments; use --help`. A successful report still has `capacity_authority=false`. It is not physical GPU readiness.

#### Fix

Use a new output name and the mode that matches the configuration you were asked to collect:

```bash
bin/compute-control-panel --help
bin/compute-control-panel --observe-nvidia
bin/compute-control-panel --observe-nvidia --html
bin/compute-control-panel --observe-node-nvidia
bin/compute-control-panel --observe-node-gpu
```

The direct commands print JSON or HTML to stdout. Prefer the saver so a failure cannot truncate an older file. Export the variables named in `--help` (`CCP_NVML_PROBE`, `CCP_NVIDIA_SMI`, `CCP_EXPECTED_GPU_UUIDS`, and the `CCP_GPU_*` variables for the Node modes) only from an authorized host. Follow the `hint` for the printed `reason_code`. Do not widen RBAC or socket permissions to change the code.

### Pool database preflight fails

#### Symptom

```text
pool database preflight: invalid configuration or credential file
pool database preflight: database connection or authority denied
```

The process exits 1. The log is that sentence alone. Paths and DSNs are not included.

#### Cause

`--check-pool-database` reads `CCP_POOL_IDENTITY_DSN_FILE`, `CCP_POOL_READER_DSN_FILE`, `CCP_POOL_IDENTITY_LOGIN`, `CCP_POOL_READER_LOGIN`, `CCP_POOL_DATABASE`, and `CCP_POOL_HOST_ROUTES` (`required` or `not-required`). The two DSN files must be distinct absolute regular files whose URLs match the logins and database. A connection failure, a server older than PostgreSQL 16, or a failed authority check all return the second sentence. This command does not apply migrations and does not mount the Pool API.

#### Fix

```bash
bin/compute-control-panel --check-pool-database
```

Provision the candidate credentials the operator recorded for this check, then rerun it. A pass prints `pool_database_preflight=PASS`. Experimental Pool SQL is not in the candidate archive. Do not use an administrator URL as a service DSN.

### The metadata listener cannot bind

#### Symptom

With no arguments, `compute-control-panel` listens for health and metadata. A bind failure logs:

```text
control plane stopped
bind: address already in use
127.0.0.1:8080
```

The default address is the literal `127.0.0.1:8080` when `LISTEN_ADDR` is unset. The operating-system error includes that address and `bind: address already in use`. This binary does not apply the Demo's loopback-only check.

#### Cause

Another process is bound to the selected address. The listener does not mount the Compute Pool API.

#### Fix

Stop the other listener, or choose another address:

```bash
LISTEN_ADDR=127.0.0.1:18080 bin/compute-control-panel
```

The startup log contains `control plane listening`. `GET /livez`, `GET /readyz`, and `GET /api/v1/meta` are the routes this process serves.

Unknown arguments log:

```text
unsupported arguments; use --help
```

```bash
bin/compute-control-panel --help
```

## kueue-observe

`make build` also writes `bin/kueue-observe`. It is a one-shot read-only Job observer. It is not the Demo and it does not listen.

### The observer is started without the required flags

#### Symptom

Stderr starts with this prefix and continues with one of these sentences:

```text
kueue-observe: read-only observation failed:
unexpected arguments or absent environment
all Job identity and credential-path flags are required
desired generation must be positive
invalid Kubernetes API service host or HTTPS port
```

The process exits 1.

#### Cause

With no flags, the identity and credential paths are empty, so the command exits before it contacts Kubernetes. `-generation` must be greater than zero. `KUBERNETES_SERVICE_HOST` and `KUBERNETES_SERVICE_PORT_HTTPS` must form an HTTPS service address. Extra positional arguments are rejected.

#### Fix

Print the identity without contacting the API:

```bash
bin/kueue-observe --version
```

An in-cluster observation needs the pinned Job flags. This example is the flag set the command requires; substitute the real tenant, workload, generation, namespace, Job name, and Job UID:

```bash
bin/kueue-observe -tenant tenant-a -workload workload-a -generation 1 -namespace ns -job job-a -uid 11111111-1111-1111-1111-111111111111 -ca /var/run/secrets/kubernetes.io/serviceaccount/ca.crt -token /var/run/secrets/kubernetes.io/serviceaccount/token
```

The default `-ca` and `-token` paths are the mounted ServiceAccount files. Set `KUBERNETES_SERVICE_HOST` and `KUBERNETES_SERVICE_PORT_HTTPS` in that environment. A passing local `make test` does not run this command in a cluster.

## Local PostgreSQL validation

Follow [LOCAL-POSTGRES-VALIDATION.md](LOCAL-POSTGRES-VALIDATION.md) for the disposable PostgreSQL 16 steps. `make test` skips database tests when `DATABASE_URL` is unset. The failures below are the ones that procedure hits before the race suite.

### Host port 5432 is already published

#### Symptom

This repository does not print a distinctive error for this case. A second `docker run` that publishes `127.0.0.1:5432` fails in the Docker client. The validation guide's "Port already in use" section records that client transcript. The sentence is not a literal in `cmd/`, `internal/`, or `scripts/`.

#### Cause

The validation container publishes host port 5432. One publisher can hold that address.

#### Fix

Remove the disposable container this procedure created, then start one server:

```bash
docker rm -f ccp-postgres-ci
docker run -d --name ccp-postgres-ci \
  -e POSTGRES_PASSWORD=compute-ci \
  -e POSTGRES_USER=postgres \
  -e POSTGRES_DB=postgres \
  -p 127.0.0.1:5432:5432 \
  postgres:16-alpine
```

Wait for `pg_isready --host=127.0.0.1 --username=postgres --dbname=postgres` to print `127.0.0.1:5432 - accepting connections`. Do not point this container at a shared port you do not own. An alternate host port is not part of that procedure.

If `docker` itself cannot talk to the daemon, use the "Docker Engine is not running" entry above.

### Migrate stops because a required role is missing

#### Symptom

The CLI symptom is the migrate entry "The server version, checksum, or a migration statement fails": the log message is `apply migrations`. The validation guide records migrations 1 through 12 committing, then `0013_provider_audit_writer_boundary.sql` failing.

The server text is the `RAISE EXCEPTION` string in the migration file. These are the missing-role sentences. They live in `migrations/*.sql`, not in Go, shell, or Python under `cmd/`, `internal/`, or `scripts/`, so they are not in a Symptom `text` block:

- `Provider audit owner must be independently provisioned with restricted NOLOGIN attributes` (`0013_provider_audit_writer_boundary.sql`)
- `ccp_kueue_job_binding must be independently provisioned as a restricted LOGIN role` (`0015_kueue_job_binding_role.sql`)
- `ccp_dra_receipt_ingest must be independently provisioned as a restricted NOINHERIT LOGIN role` (`0017_dra_unprepare_receipt_role.sql`)
- `HostIdentity guard owner must be independently provisioned as a restricted NOLOGIN NOINHERIT role` (`0022_host_identity_bindings.sql`)
- `ccp_host_session_guard_owner must be independently provisioned as restricted NOLOGIN NOINHERIT` (`0023_host_session_fencing.sql`)
- `ccp_host_session_writer must be independently provisioned as restricted LOGIN NOINHERIT` (`0023_host_session_fencing.sql`)

The same files raise different sentences when a role exists but has extra ownership or grants. The driver appends ` (SQLSTATE P0001)` to a `RAISE EXCEPTION` that does not set its own SQLSTATE. That suffix comes from the driver, not from a Go string.

#### Cause

Migrations 0013, 0015, 0017, 0022, and 0023 refuse to continue until those roles exist with the restricted attributes in the SQL. The validation workflow creates them before `go run ./cmd/migrate`. A failed file does not roll back earlier committed versions. `schema_migrations` then stops at the last committed version.

#### Fix

On a fresh disposable database only, create the six roles, then migrate twice from the repository root:

```bash
PGPASSWORD=compute-ci psql --host=127.0.0.1 --username=postgres --dbname=postgres \
  --set=ON_ERROR_STOP=1 \
  --command="CREATE ROLE ccp_provider_audit_owner NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS" \
  --command="CREATE ROLE ccp_host_identity_guard_owner NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS" \
  --command="CREATE ROLE ccp_host_session_guard_owner NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS" \
  --command="CREATE ROLE ccp_host_session_writer LOGIN PASSWORD 'host-session-ci-only' NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS" \
  --command="CREATE ROLE ccp_kueue_job_binding LOGIN PASSWORD 'kueue-binding-ci-only' NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS" \
  --command="CREATE ROLE ccp_dra_receipt_ingest LOGIN PASSWORD 'dra-ingest-ci-only' NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS"
export GOTOOLCHAIN=local
export DATABASE_URL='postgres://postgres:compute-ci@127.0.0.1:5432/postgres?sslmode=disable'
unset MIGRATIONS_DIR
go run ./cmd/migrate
go run ./cmd/migrate
```

Those passwords are the disposable validation values. If this database already applied a partial set, remove the container with `docker rm -f ccp-postgres-ci`, start a new `postgres:16-alpine` as in the previous entry, create the roles again, and migrate. Do not edit applied SQL or the migration ledger.

An extracted bundle uses the passwordless `CREATE ROLE` statements in [CANDIDATE-BUNDLE.md](CANDIDATE-BUNDLE.md) and then:

```bash
"$ccp_bundle/bin/migrate"
```

Run that twice as well. Expect the second run to log `migrations complete` and `applied=[]`.
