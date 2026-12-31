# CCP React Console — unsigned local preview

This separate native Linux bundle contains only **ccp-demo** and **ccp-console**
with embedded React assets. It does not replace the five-binary CCP candidate,
does not deploy Kubernetes components, and is not a signed release. The default
legacy UI/API-only behavior is unchanged; use `-ui-react` explicitly.

## Verified fixed preview

The successful [main React workflow run 51565588913](https://github.com/avaargsh/compute-control-panel/actions/runs/51565588913)
produced the native Linux/amd64 preview, Docker image, Helm reader chart and
real browser evidence from `ae01de403ecfd5811008bfb0ba09244f231a2b09`.
These are historical CI artifacts, **not a permanent release download**.

- Native preview artifact 17759028157 (retention until 2026-12-31 10:33 UTC).
- GitHub wrapper ZIP SHA-256: `30c438458765f1f2a27ecfae4b91e760baa468172f2b3ff459f4138f6dfd9142`.
- Inner `.tar.gz` SHA-256: `4948f18ccfcf488045bf26777d4a269d90c841864feef73bdca32cb2a81741ec`.
- Real browser evidence is [preserved in the screenshot gallery](../product/screenshots/README.md).
  The Live screenshot lane uses an isolated HTTPS inventory fixture, not
  physical GPU hardware.

For a retained copy, first verify the wrapper ZIP and extract the archive
and sidecar together. Pass the **inner archive** digest, never the ZIP digest,
to the verifier below from a trusted checkout of that exact source.
These checksums are integrity checks, not a publisher signature.

### Durable public-source install

The source fallback does not depend on artifact retention, GPU, Kubernetes,
PostgreSQL or GitHub read credentials. It requires Go 1.27.5, Node 22, npm,
make, Git, Bash, Python 3 and network access for dependency downloads:

```sh
git clone https://github.com/avaargsh/compute-control-panel.git
cd compute-control-panel
git checkout --detach d9c1319465f08825bfaea8cf9dc2cd5160542344
python3 -B scripts/react-first-run.py --expect-source d9c1319465f08825bfaea8cf9dc2cd5160542344
```

The command builds, starts an isolated Demo, independently checks three
synthetic Nodes and two GPU resource reports, then stops that exact process.
It emits a JSON receipt with the source, build version, synthetic result and
interactive start command. Use that command (below) from the same checkout
to start a separate interactive instance:

```sh
bin/react/ccp-demo -addr 127.0.0.1:0 -ui-react
```

Open the printed loopback URL. From another terminal use its actual
`origin` with `python3 -B scripts/verify-demo.py --json --origin "$origin"`.
Confirm the expected synthetic facts and unknown physical status, then stop
the owned foreground process with Ctrl-C. Do not stop unrelated processes
or delete an existing installation. Source builds are not signed or
byte-identical to the CI archive.

## Verify before extracting

Obtain the archive and adjacent `.sha256` from a successful
[React Console CI run](https://github.com/avaargsh/compute-control-panel/actions/workflows/react-console.yml).
The workflow builds pull-request test merges and relevant changes on `main`;
maintainers can also run it manually on `main` when an artifact expires.
The read-only workflow publishes Actions artifacts, not GitHub Releases.
Record the trusted **tested source SHA** (the test merge or exact main commit)
and **archive SHA-256** from that run's verification log independently of the downloaded archive. The checksum is not a
digital signature. Use the verifier from the same reviewed source checkout:

    mkdir -p /path/to/trusted-private-directory
    python3 -B scripts/verify-react-preview.py /path/to/ccp-react-preview-SHA-linux-amd64.tar.gz \
      --expect-source SHA --expect-digest DIGEST \
      --extract-to /path/to/trusted-private-directory

Replace SHA and DIGEST with the actual 40-character Git SHA and 64-character
archive digest. The verifier rejects wrong identity, missing or extra files,
non-regular members, altered payloads and preexisting extraction destinations.
It does not execute the binaries. In the extracted directory run:

    sha256sum -c SHA256SUMS
    bin/ccp-demo --version
    bin/ccp-console --version

## Demo (synthetic)

    bin/ccp-demo -addr 127.0.0.1:8081 -ui-react

Open http://127.0.0.1:8081 on the same machine. No Node, Vite, frontend directory,
Kubernetes, credentials or GPU hardware are necessary. The browser host needs a
Chinese-capable system font (for example PingFang, Microsoft YaHei or Noto Sans
CJK SC). On a minimal Linux desktop, install the OS-provided CJK font package
if Chinese labels appear as squares; the app does not fetch web fonts.

The resource views use the same read-only snapshot and its provenance. Select
**界面主题** to follow the operating-system preference or explicitly choose light
or dark for the current page session; no preference or authentication token is
persisted in browser storage. Collapse the desktop navigation without changing
the selected scope. On narrow screens, wide reports can scroll within their
labelled table region. Reports shown in Demo are synthetic, and unavailable
physical device information remains unknown.

The React Console workflow captures real browser images of the GPU report
screen at desktop and mobile widths, including both themes, only after its
actual handler acceptance. The screenshot artifact includes the precise source
SHA; the Live lane uses an isolated Kubernetes HTTPS fixture. These images are
not physical GPU or production monitoring evidence.


## Live (read-only, single administrator)

Use the existing trusted loopback TLS certificate/key, bcrypt verifier, tenant,
project, cluster and least-privilege Kubernetes Node-reader credentials. The
certificate must contain IP SAN 127.0.0.1; trust its CA in your browser. Do not
expose this listener to a LAN or the Internet. For example:

    bin/ccp-console -addr 127.0.0.1:8443 -ui-react \
      -tls-cert /path/to/cert.pem -tls-key /path/to/key.pem \
      -admin-user admin -admin-bcrypt-file /path/to/verifier \
      -tenant TENANT -project PROJECT -cluster CLUSTER \
      -kube-api https://KUBERNETES-API -kube-ca /path/to/kube-ca.pem \
      -kube-token-file /path/to/token -gpu-resources nvidia.com/gpu \
      -check-config

Replace every placeholder with your actual authorized configuration. Use the
same flags and credential files for all three steps, in this order:

1. Run with `-check-config`. Exit 0 and `console local configuration valid`
   mean the local TLS certificate/key, bcrypt verifier, scope, Kubernetes
   HTTPS origin, CA and token file passed validation. This makes no Kubernetes
   request and does not check whether the Console port is free.
2. Replace `-check-config` with `-check-node-source`. Exit 0 and
   `console Node source read verified` mean the configured read-only Node
   inventory request completed. It reports only Node and GPU resource-report
   counts and `physical_gpu_verified=false`. Neither zero reports nor positive
   counts prove physical GPU availability. No Console listener or browser
   session is created.
3. Only after both checks pass, remove the preflight flag to listen. Open
   https://127.0.0.1:8443 in a browser that trusts the local certificate, sign
   in, verify the project and source, inspect Nodes/GPUs, and confirm logout.

If either check fails, stop and correct the configuration before retrying.
Use the stable online reason code, not credential values:

| Code | Check |
| --- | --- |
| SOURCE_CREDENTIALS | Readable nonempty dedicated token file; rotate securely. |
| SOURCE_AUTHENTICATION | Token expiry and audience; request a replacement from the administrator. |
| SOURCE_PERMISSION | Dedicated reader's list-only Node RBAC; do not add cluster-admin. |
| SOURCE_UNAVAILABLE | Approved API origin, network reachability and TLS trust; do not bypass certificate verification. |
| SOURCE_INVALID | Response shape, bounds and observation contract; do not use partial results. |

The two preflight flags are mutually exclusive. Do not combine
`-ui-react` with `-ui-enable`. The native Linux candidate supports explicit scoped GPU-reference configuration; the default native/container/Helm reader remains reference-disabled. See the Live Console quickstart for the independent credential and socket boundary. Enabled-source browser and deployment acceptance are not established by either preflight. No Live-to-Demo fallback.
A successful Node-source check is not browser-session, GPU-reference,
physical-device or production acceptance.

## Evidence boundaries

BUILD-INFO binds source revision, native architecture, toolchain, npm lock
digest and build date. The two legal collections contain linked Go module /
toolchain documents and the Vite-observed locked runtime npm package legal texts,
plus conservative Vite distribution legal text for generated helpers. SBOM.cdx.json
is scoped CycloneDX 1.6 evidence for the two Go binaries, linked modules, observed
npm packages, helper attribution and embedded build asset hashes. Its composition
is incomplete: it is not a full build dependency or OS inventory, security or
legal approval, a signature, or physical GPU readiness evidence. No deployment,
allocation, GPU References parity, or production acceptance is claimed.

## Optional local Docker preview (Linux/amd64)

The separate React container is a Docker image archive for local testing, not
a registry publication or Kubernetes deployment. It contains the exact two
verified binaries and their native preview metadata under
`/opt/ccp-react-preview/`, with a scratch base (no shell, Node, or additional
OS packages). The image's default user is 65532:65532 and its default command
is the Live offline configuration check, which fails without configuration.

To build from an independently verified native archive using a local Docker
daemon, use the same source checkout as the native verifier:

    mkdir /path/to/new-output-directory
    bash scripts/package-react-container.sh /path/to/ccp-react-preview-SHA-linux-amd64.tar.gz \
      SHA DIGEST /path/to/new-output-directory

The script refuses to overwrite an existing archive or image tag. It builds only from the
verified extraction, not the repository or a mutable base image. It emits a
compressed Docker image archive and checksum. Alternatively download the
container artifact from the successful exact-source React Console CI run.
Obtain the expected **container archive SHA-256**, **image ID**, native archive
SHA-256 and exact source SHA independently from that run's package and
payload verification logs. Check the archive digest before loading it:

    sha256sum ccp-react-container-SHA-linux-amd64.tar.gz
    docker image load --input ccp-react-container-SHA-linux-amd64.tar.gz
    docker image inspect ccp-react-preview:SHA

Compare the digest, image ID, revision and originating native archive digest
(label `io.ccp.react.preview.archive.sha256`) with the trusted run evidence.
Do not load an untrusted Docker archive. These identifiers are not signatures.

On a native Linux Docker host, run the synthetic Demo with no credentials:

    docker run --pull never --rm --network host --read-only --cap-drop ALL \
      --security-opt no-new-privileges \
      --entrypoint /opt/ccp-react-preview/bin/ccp-demo ccp-react-preview:SHA \
      -addr 127.0.0.1:8081 -ui-react

For Live, place only the authorized console certificate, private key,
bcrypt verifier, Kubernetes CA and least-privilege Node-reader token in a
dedicated private directory owned by your unprivileged host account. Use a
read-only mount and your numeric host UID/GID so credentials need not be
made world-readable. For example, with absolute path `/path/to/credentials`:

    docker run --pull never --rm --network host --read-only --cap-drop ALL \
      --security-opt no-new-privileges --user "$(id -u):$(id -g)" \
      --mount type=bind,src=/path/to/credentials,dst=/credentials,readonly \
      ccp-react-preview:SHA -addr 127.0.0.1:8443 -ui-react \
      -tls-cert /credentials/cert.pem -tls-key /credentials/key.pem \
      -admin-user admin -admin-bcrypt-file /credentials/verifier \
      -tenant TENANT -project PROJECT -cluster CLUSTER \
      -kube-api https://KUBERNETES-API -kube-ca /credentials/kube-ca.pem \
      -kube-token-file /credentials/token -gpu-resources nvidia.com/gpu \
      -check-config

Do not run as root or mount a kubeconfig, Docker socket, or unrelated files.
After the offline check passes, replace `-check-config` with
`-check-node-source` using the same read-only mount, numeric UID/GID and
network settings. Stop on any nonzero exit; use the reason-code table above.
Only after both checks pass, remove the preflight flag and start the Console.
Use the same browser TLS trust requirement as the native preview. Host networking preserves the
actual loopback bind; these instructions intentionally do not publish ports,
use wildcard addresses or broaden network access. Host networking reduces
network isolation; use only a trusted local Linux host. Docker Desktop,
rootless/user-namespace remapping and non-amd64 container delivery are not
validated.

The CI loads the saved image, compares its complete application payload to
the verified native extraction, tests the hardened nonroot runtime and
real Chromium Demo/Live workflows against the same disposable HTTPS
fixture. The existing legacy images and release candidate are unchanged.

## Optional Helm reader (identity only)

The existing `ccp-console-reader` chart provisions only a ServiceAccount and
cluster-scoped Node-list RBAC. It does not
deploy a React workload, Service, ingress, credential Secret or GPU plugin.
The browser and Live container remain on the authorized local Linux host.

The React CI packages the chart from the same committed source as the verified
reloaded container, checks its rendered manifests and SHA-256, and uses that
exact chart archive on a disposable pinned kind cluster. The test retains the
same authenticated Chromium session and container through install, same-chart
upgrade (Helm revision 2), rollback (revision 3), token replacement, denial,
uninstall, isolated second-reader recovery and server-confirmed logout. It
checks the actual Kubernetes Node name/UID, least-privilege grants and revoked
credential preflight. No physical devices are installed or inferred.

The unsigned chart artifact is uploaded only after these gates pass. Obtain its
trusted source, chart digest and corresponding image identity independently from
the successful CI logs; verify the downloaded chart SHA-256 before installing.
Download the separate reader chart artifact from that same successful CI run.
After independently verifying its chart archive SHA-256, extract the chart into
a new private directory and open `ccp-console-reader/README.md` inside that
directory. The React preview archive itself does not contain the chart or its
guide. Use the chart's documented dedicated namespace and short-lived token
workflow only in an authorized cluster. No chart or image is published to a registry,
and this is not legal approval, signing, production installation or physical GPU
acceptance.
