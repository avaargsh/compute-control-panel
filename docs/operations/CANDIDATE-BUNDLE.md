# CCP candidate bundle — Linux local preview

This is an **unsigned, non-production candidate**, not a GitHub Release.
It contains five native Linux binaries, only the numbered SQL migrations from
the same source revision, and a checksum manifest. No experimental Pool
candidate SQL, test fixtures, credential files, private keys, or source tree
are included. A build SHA and checksum identify bytes; neither is a signature,
a complete software supply-chain attestation, or proof of production acceptance.

## Build from the integrated candidate source

Use a clean Git checkout and the Go toolchain pinned by the repository CI.
The package is for the native Linux OS/architecture, not a cross-build.
If the generated `bin/` directory already exists, use `make clean` first.

```bash
make package
```

The build uses the existing Make target with CGO disabled, no Go workspace,
read-only module mode and the source SHA as the candidate version. The output
is `dist/ccp-candidate-<source SHA>-linux-<arch>.tar.gz` plus the adjacent
`.sha256` file. The build date defaults to the source commit timestamp (or the
explicit valid `SOURCE_DATE_EPOCH`). This does not promise byte-for-byte
reproducibility. Existing bundles are not overwritten; `make clean` only
removes `bin/`, not `dist/`.

## Verify before extracting or executing

Download both files from the same trusted candidate CI run or local build.
Replace the example filename with the exact artifact basename.

```bash
archive=ccp-candidate-REPLACE_WITH_SOURCE_SHA-linux-amd64.tar.gz
sha256sum -c "$archive.sha256"
tar -xzf "$archive"
cd "${archive%.tar.gz}"
sha256sum -c SHA256SUMS
cat BUILD-INFO.txt
bin/compute-control-panel --version
bin/ccp-console --version
```

The five expected binaries are `ccp-demo`, `ccp-console`,
`compute-control-panel`, `migrate`, and `kueue-observe`. Compare the
reported commit with the source and CI run. Do not extract or run untrusted
archives based only on a checksum delivered alongside them.

## Run a local preview

No database or cluster is needed for the synthetic Demo:

```bash
bin/ccp-demo -addr 127.0.0.1:8081
```

Open http://127.0.0.1:8081 on the same machine. The control-plane binary
without arguments serves only health and metadata; it does not mount the
Compute Pool API. The Live Console is an independent opt-in local HTTPS
preview and needs administrator-provisioned bcrypt/TLS and scoped read-only
Kubernetes credentials. Follow the `docs/product/LIVE-CONSOLE-LOCAL-QUICKSTART.md` at the exact Git revision
recorded in BUILD-INFO.txt, skipping its build step.

For database setup, use the matching numbered `migrations/` directory and
the reviewed DBA procedure from that same source revision. PostgreSQL 16+
and separate restricted roles are required. Neither extracting the archive
nor running the Demo applies migrations. The Pool database preflight command
checks already-provisioned candidate credentials only; the experimental Pool
schema is deliberately **not** included in the archive or installed by the
numbered migration runner. Do not manually promote candidate SQL or use
administrator credentials as service credentials.

Independent review, main-branch governance, physical GPU evidence, and
production deployment acceptance remain separate gates.
