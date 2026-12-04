# CCP Live Console — local HTTPS read-only preview

**Status:** opt-in loopback-only preview included in this repository on `main`. A fresh clone contains `cmd/ccp-console` and the commands below build `bin/ccp-console` from that checkout. An extracted candidate bundle is an optional alternate install; it is not required to follow this guide from source. This is **not** a production release, **not** the unauthenticated [synthetic Demo](DEMO-CONSOLE-QUICKSTART.md), **not** the default CCP service, and **not** approved for internet/LAN exposure or production use. Independent review, [#166 governance](https://github.com/avaargsh/compute-control-panel/issues/166), and production packaging remain pending.

The separate `cmd/ccp-console` executable exposes a **single-administrator** HTTPS API on explicit `127.0.0.1:<port>`. Its dependency-free embedded Live browser UI is disabled by default and enabled with `-ui-enable`. It reads Kubernetes Node `status.capacity` / `status.allocatable` through a scoped read-only ServiceAccount token and reports GPU quantities with **UNKNOWN** physical availability. It cannot allocate or release devices.

## Requirements and boundaries

- Go **1.27.0 or newer** already selected as `go` on `PATH` when building from a source checkout (`go.mod` requires Go 1.27.0; CI pins Go **1.27.4**). `make` forces `GOTOOLCHAIN=local` and does not download a newer toolchain. Before `make build`, `GOTOOLCHAIN=local go version` must report `go1.27`. With Ubuntu's Go 1.22.2 at `/usr/bin/go`, `make build` stops with `go: go.mod requires go >= 1.27.0 (running go 1.22.2; GOTOOLCHAIN=local)` and does not write binaries. An extracted candidate bundle does not need a local Go toolchain.
- `openssl`, `curl`, and `jq`. `htpasswd` is the Apache password utility (Debian/Ubuntu package `apache2-utils`). It is not part of a minimal system install. The command in section 1 prompts for the password; do not pass it with `-b`. `curl` and `jq` verify the API and logout without printing session secrets.
- For the Node read: `kubectl` aimed at an already reachable **HTTPS** Kubernetes API, and permission to create the example ServiceAccount on a **disposable non-production** cluster. This guide does not install a cluster. The origin `https://127.0.0.1:6443` below is only a shape example; use the origin `kubectl` prints for the selected context. A local kind cluster listens on a high port of `127.0.0.1`, not necessarily 6443. You also need its verified CA PEM; a **dedicated, time-bounded, rotatable ServiceAccount bearer-token file** that can only **list core/v1 Nodes**, not workloads or Secrets; and administrator-selected cluster, tenant and project IDs. Do not use cluster-admin credentials or a kubeconfig's client private key as the reader token.
- A private workspace for the bcrypt verifier, TLS key, and session cookies (`umask 077`). Keep the verifier in a regular file containing the bcrypt hash (at most 256 bytes). Never add these files to Git, pass the password on a command line, or log them.
- This preview requires direct TLS to the local server. No reverse proxy, port forwarding, shared host, public load balancer, ingress, wildcard listener, `X-Forwarded-Proto` trust, or persistent/HA browser sessions.

## 1. Create local-only development credentials

From the repository root or extracted bundle root:

```bash
umask 077
work="$(mktemp -d)"
# htpasswd prompts for the password: do NOT use -b or put it in shell history.
htpasswd -n -B -C 12 admin | cut -d: -f2- > "$work/admin.bcrypt"
test -s "$work/admin.bcrypt"
# Development self-signed TLS certificate with a literal IP SAN.
openssl req -x509 -newkey rsa:3072 -sha256 -nodes -days 1 \
  -keyout "$work/console.key" -out "$work/console.crt" \
  -subj "/CN=CCP loopback-only development" \
  -addext "subjectAltName=IP:127.0.0.1" \
  -addext "extendedKeyUsage=serverAuth" \
  -addext "keyUsage=digitalSignature"
chmod 600 "$work/admin.bcrypt" "$work/console.key" "$work/console.crt"
```

The certificate is intended **only for disposable localhost testing**. It does not prove enterprise/browser trust. Validate the exact IP SAN, expiry and EKU; do not disable certificate verification with `curl -k`.

## 2. Supply a least-privilege Kubernetes reader

An administrator should provision a dedicated ServiceAccount and **list-only** Node RBAC on the disposable cluster, then securely provide its CA, API origin, and token.

### Helm-managed reader (verified candidate bundle)

From the candidate source or verified extracted bundle root, use the
[reader chart](../../charts/ccp-console-reader/README.md). Confirm that the
selected Kubernetes context is the authorized disposable cluster before
running the following. The chart installs only the reader identity and
Node-list RBAC, not the local HTTPS Console.

```bash
kubectl config current-context
helm lint charts/ccp-console-reader
helm upgrade --install ccp-reader charts/ccp-console-reader \
  --namespace ccp-preview --create-namespace --atomic --wait
kubectl auth can-i list nodes \
  --as=system:serviceaccount:ccp-preview:ccp-reader-reader
kubectl auth can-i list secrets --all-namespaces \
  --as=system:serviceaccount:ccp-preview:ccp-reader-reader
```

Proceed only if the first permission check returns `yes` and the
second returns `no`. Independently check other administrator-created
bindings. Using the private workspace from section 1, the administrator
can issue a time-bounded token directly into a file rather than the terminal:

```bash
umask 077
kubectl -n ccp-preview create token ccp-reader-reader --duration=1h > "$work/node-reader.token" &&
chmod 0600 "$work/node-reader.token" &&
test -s "$work/node-reader.token"
```

Stop if any command failed. Use this file as `KUBE_TOKEN_FILE` in section 3, with the
administrator-verified API origin and CA. For rotation, write a new
token to a private temporary file in the same directory and replace the
reader file atomically only after successful issuance; the Console rereads
it without restarting. For upgrade or uninstall, follow the chart guide
using the same release and namespace. Stop the Console and remove private
local credentials when done; uninstall removes only chart-owned grants,
not unrelated administrator grants.

### Alternative: manually managed reader

If not using Helm, review and apply this example RBAC manifest in a
non-production cluster instead (do not install both readers for the same
preview):

```yaml
apiVersion: v1
kind: ServiceAccount
metadata:
  name: ccp-console-reader
  namespace: default
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: ccp-console-node-list
rules:
  - apiGroups: [""]
    resources: ["nodes"]
    verbs: ["list"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: ccp-console-node-list
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: ccp-console-node-list
subjects:
  - kind: ServiceAccount
    name: ccp-console-reader
    namespace: default
```

Save the manifest above as `$work/reader.yaml`. Apply it only after selecting the disposable cluster's kubectl context. The names below are shell variables and files for later flags. `ccp-console` does not read them from the environment.

```bash
kubectl apply -f "$work/reader.yaml"
kubectl create token ccp-console-reader --duration=1h > "$work/node-reader.token"
chmod 600 "$work/node-reader.token"
test -s "$work/node-reader.token"
kubectl config view --raw --minify \
  -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' \
  | base64 -d > "$work/kubernetes-ca.pem"
chmod 600 "$work/kubernetes-ca.pem"
openssl x509 -in "$work/kubernetes-ca.pem" -noout -subject >/dev/null
KUBE_API="$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')"
case "$KUBE_API" in
  https://*) printf '%s\n' "$KUBE_API" ;;
  *) printf 'Kubernetes API origin must be https\n' >&2; exit 1 ;;
esac
```

On first apply, success is `serviceaccount/ccp-console-reader created`, `clusterrole.rbac.authorization.k8s.io/ccp-console-node-list created`, and `clusterrolebinding.rbac.authorization.k8s.io/ccp-console-node-list created` (a rerun says `unchanged`). `openssl` exits 0. The printed origin starts with `https://`. Do not print the token file. Store it with mode `0600`, rotate it before expiry, and revoke it promptly. **Do not** assume this minimal example is sufficient for enterprise IAM, issuer/audience, network or credential-rotation policy. The Kubernetes CA must verify the exact `-kube-api` HTTPS origin. A CA that is not valid PEM and a token file that is empty fail separately, as `Kubernetes CA file contains no valid PEM certificates` and `Kubernetes token file must be a readable regular file containing one nonempty token`. Neither message prints the credential value or its path.

## 3. Install and start the opt-in HTTPS Console

From the integrated candidate checkout, build the user-facing binaries with the existing Make target. Keep the binary in its distinct build directory; the private credential directory from step 1 is separate. This does not enable the Console in the default CCP service. Record the embedded version before starting it.

```bash
make build
CONSOLE_BIN="$(pwd -P)/bin/ccp-console"
"$CONSOLE_BIN" --version
```

For an extracted candidate bundle, first verify `SHA256SUMS` as described
in the bundle README, then run only the following from the bundle root
instead of `make build`. Run the packaged binary directly from its verified,
version-specific extraction directory; do not overwrite the binary in an
older extracted bundle:

```bash
CONSOLE_BIN="$(pwd -P)/bin/ccp-console"
"$CONSOLE_BIN" --version
```

Replace only the example cluster endpoint and scoped identifiers with actual administrator-approved values:

```bash
KUBE_API="https://127.0.0.1:6443"           # actual verified Kubernetes API origin
KUBE_CA="/secure/path/kubernetes-ca.pem"     # PEM, not a client key
KUBE_TOKEN_FILE="/secure/path/node-reader.token"
"$CONSOLE_BIN" \
  -addr "127.0.0.1:8443" \
  -tls-cert "$work/console.crt" \
  -tls-key "$work/console.key" \
  -admin-user admin \
  -admin-bcrypt-file "$work/admin.bcrypt" \
  -tenant "tenant-a" -project "project-a" -cluster "cluster-a" \
  -kube-api "$KUBE_API" -kube-ca "$KUBE_CA" \
  -kube-token-file "$KUBE_TOKEN_FILE" \
  -gpu-resources "nvidia.com/gpu"
```

To validate local startup inputs first, append `-check-config` to that command. Supply options as flags only; the executable rejects unexpected positional arguments. The check exits without listening or contacting Kubernetes. It validates the local certificate, bcrypt verifier, scope, Kubernetes HTTPS origin, CA PEM and initial token file contents. A token must be a readable regular file of at most 8192 bytes containing one nonempty printable ASCII token (surrounding whitespace is trimmed); projected token symlinks remain supported. The same check runs at startup, and every inventory request rereads the credential so rotation does not require a restart. A CA failure and a token failure produce separate diagnostic messages without printing credential values or paths. This is a local check: it does not check whether the port is free, the API is reachable, or the token is authorized; still perform the authenticated read below.

For an explicit **online Node-source preflight**, use the same launch arguments with `-check-node-source` instead of `-check-config`. It first validates local startup inputs, then uses the configured TLS CA, rotating ServiceAccount token and trusted project scope to perform the normal bounded read-only Node inventory collection, without binding the Console port or creating a browser session. Success reports only the Node and GPU resource-report counts and `physical_gpu_verified=false` (zero reports is a successful empty read, not a physical GPU count). Local configuration failures retain their local diagnostic; a failed upstream read exits 1 and prints only a stable reason code: `SOURCE_CREDENTIALS`, `SOURCE_AUTHENTICATION`, `SOURCE_PERMISSION`, `SOURCE_UNAVAILABLE`, or `SOURCE_INVALID`. An interrupted or timed-out response body is `SOURCE_UNAVAILABLE`; fully received malformed or oversized data is `SOURCE_INVALID`. Neither a preflight nor an authenticated read publishes a partial inventory when a later page fails. Do not paste secrets into commands or increase RBAC privileges. The modes are mutually exclusive. This only verifies the Node source, not Console API response limits, browser authentication, optional GPU-reference collection, physical devices, or GPU readiness; still perform the authenticated browser/API read below.

The API refuses non-loopback bind, missing/invalid certificate or key, unexpected certificate IP SAN, wrong Origin, invalid bcrypt hash, and mismatched tenant/project inventory scope. The command above leaves the browser UI disabled (GET `/` returns 404). Append `-ui-enable` to the same launch command to enable the embedded UI; this does not change Kubernetes RBAC or enable mutation endpoints. The `-gpu-resources` flag accepts explicit comma-separated extended-resource names. Ensure the local API port is available. After the port is bound, the server logs `console HTTPS listener bound` with the exact local URL. This is not a Kubernetes readiness check; verify the authenticated read in the next section.

## 4. Verify anonymous denial, authenticated read, and logout

In a **second terminal**, set `work` to the private directory created above. Use the same loopback address and port as the server:

```bash
umask 077
origin="https://127.0.0.1:8443"
expect_status() {
  local expected="$1" actual
  shift
  actual="$(curl -sS --cacert "$work/console.crt" -o /dev/null -w '%{http_code}' "$@")" || return
  if [ "$actual" != "$expected" ]; then
    printf 'Expected HTTP %s, got %s\n' "$expected" "$actual" >&2
    return 1
  fi
  printf 'HTTP %s\n' "$actual"
}

# The upstream Kubernetes reader must not be called.
expect_status 401 "$origin/api/v1/observations"
# UI and GPU references stay off until their flags are set.
expect_status 404 "$origin/"
expect_status 404 "$origin/api/v1/gpu-references"
```

Privately create `$work/login.json` containing exactly `{"username":"admin","password":"<the interactively provisioned password>"}` with mode `0600`. Do not paste real credentials into terminal history or send them to a public endpoint. Run the following block and stop if a command fails:

```bash
curl -fsS --cacert "$work/console.crt" -c "$work/cookies" -o /dev/null \
  -H "Content-Type: application/json" -H "Origin: $origin" \
  --data-binary "@$work/login.json" "$origin/api/v1/console/login" &&
curl -fsS --cacert "$work/console.crt" -b "$work/cookies" \
  -o "$work/session.json" "$origin/api/v1/console/session" &&
jq -e '.authenticated == true' "$work/session.json" >/dev/null &&
curl -fsS --cacert "$work/console.crt" -b "$work/cookies" \
  -o "$work/observations.json" "$origin/api/v1/observations" &&
jq -e '.data_mode == "live" and (.items | type == "array")' \
  "$work/observations.json" >/dev/null
```

Success is exit 0. The observations file has `"data_mode":"live"` and an `items` array limited to the configured project. Delete that file with the private workspace; do not publish it. Login sets a `__Host-ccp_session` cookie with `Secure`, `HttpOnly`, `Path=/`, and `SameSite=Strict`. An invalid or forbidden Node reader returns HTTP 502 with `"code":"OBSERVATION_SOURCE_FAILED"` and a `reason_code` (for example `SOURCE_PERMISSION`) rather than falling back to synthetic data. That body has no `"data_mode":"demo"`. For a `NodeGPUResource` observation, `resource.node_uid` identifies the owning Kubernetes Node. Compare the cluster ID and this UID across reads rather than assuming a replacement Node with the same name is the old one. `resource.uid` remains unset for the GPU count: Node allocatable is **not** unallocated/free GPU capacity, and there is no physical device UID proof. Current counts remain `UNKNOWN` for hardware availability; expired observations are `STALE`. Zero GPU items means the named extended resource was not reported. It is not a count of physical GPUs.

To revoke the session without putting its CSRF token in terminal output or command arguments, pass curl a private header file. Deliberately replay the old cookie to check server-side revocation:

```bash
jq -er '.csrf_token | select(type == "string" and length > 0) | "X-CCP-CSRF: " + .' \
  "$work/session.json" > "$work/logout.headers" &&
expect_status 204 -b "$work/cookies" -H "Origin: $origin" \
  -H "@$work/logout.headers" -X POST "$origin/api/v1/console/logout" &&
expect_status 401 -b "$work/cookies" "$origin/api/v1/observations"
```

Do not log or share the session JSON, logout header file, login JSON, cookie jar or any private key.

## 5. Optional: use the embedded Live browser UI

Stop the API-only process and restart the exact launch command from section 3
with the additional `-ui-enable` flag. Keep the same loopback origin and
verified TLS certificate. This serves the built-in HTML, CSS and JavaScript;
no separate frontend build, npm install or reverse proxy is required.

In a browser that trusts the intended local development certificate/CA through
an approved, temporary trust configuration, navigate directly to
`https://127.0.0.1:8443/` (or the exact configured port). Do not disable TLS
verification or bypass browser certificate warnings. If browser trust cannot
be configured safely, use the CA-pinned curl checks in section 4 instead.

Expected manual acceptance:

1. Before login, the Live page shows `未登录或会话已过期，请登录。` and no Node or GPU results; it does not repeatedly poll a denied session. Use **前往登录** to focus the credential form without sending a request. Invalid credentials or rate limiting give a distinct retry message. After a successful login, an upstream data failure instead shows a recovery panel with **重新读取**. Known source failures retain HTTP 502 and `OBSERVATION_SOURCE_FAILED` and include a fixed `reason_code` for local credential failure, upstream authentication, RBAC denial, unavailability or invalid evidence. The browser verifies the same session before displaying a source diagnosis and uses these codes only to select static guidance; unknown or unrecognized responses use the generic recovery panel, and raw server errors or credentials are never displayed. If logout is unconfirmed, **重试退出** retries logout without reading observations. No recovery action bypasses session verification.
2. Sign in with the administrator credentials created in section 1. Confirm the password input clears and the status becomes `Live 数据已验证` for an authorized source.
3. Open **Dashboard**, **Clusters**, and **GPUs**. Compare the displayed Node and reported GPU resource counts with the authenticated API response from section 4. Dashboard and GPUs group counters by their exact extended resource name: whole GPUs, MIG slices and other accelerator types are not added together. The summary names even a single reported type. Select **查看明细** in a summary row to open GPUs with that exact type (or missing/invalid name), clear previous search/status filters and details, and start on page 1 without changing the full-snapshot totals. Expired or invalid-time reports do not form a current total, although raw records remain visible with their status. A reported allocatable value is not an available/free GPU count. In Clusters and the raw rows in GPUs, verify the returned Node UID (owning Node UID for GPU counters; never a physical device UID), project, cluster, resourceVersion, source revision, and original observation/expiry timestamps. Unknown or expired evidence displays a readable diagnosis and the original source reason code. A cordoned Ready=True Node is shown as 需关注 (NODE_UNSCHEDULABLE); cordon does not hide Ready=False, unknown/missing/conflicting Ready evidence or termination. The Ready metric counts only current AVAILABLE Node observations, not cordoned nodes. Each render evaluates freshness at a single browser-clock instant for metrics, filters, rows and details; an expiry crossed during rendering schedules an immediate repaint without an additional API request. An omitted owner UID remains unreported rather than being inferred from a Node name.
4. Dashboard previews at most 50 Node rows. Its first panel provides exact status drill-down to Clusters from any nonzero Node attention category (degraded, unavailable, unknown or stale). These counts use the complete verified snapshot and the same effective status as row filtering; zero categories are disabled and the breakdown is hidden when all observations are Ready. Pending or failed session/data reads withdraw the overview. Node Ready does not establish physical GPU availability. In Clusters and GPUs, search the raw rows by Node name/owning Node UID, cluster/project, extended resource name, source reason code or source/resource version. In Clusters, combine with the effective Node status selector (including all attention records); on GPUs, the same control instead offers **观察新鲜度** (current, time unverified, expired), with physical device status always explicitly unverified. Navigate pages of 50 matching records. When results span multiple pages, Previous/Next also appear below the raw table with the same matching range. Bottom navigation preserves filters and moves focus/scroll to the new page of records; single-page results do not show redundant controls. On GPUs, combine those filters with **精确资源类型** for an exact extended resource name or missing/invalid name, chosen only from the verified snapshot. During Live verification resource-type options are withdrawn. A selected type absent from the next snapshot matches nothing instead of broadening the filter; the selector shows a generic missing-type option until changed or reported again. Confirm the full authorized snapshot metrics and per-resource totals do not change, and that zero matches are distinct from an empty snapshot. Zero matches with existing data offer an inline **清除筛选** action that restores the list without another request. A verified empty Node/GPU snapshot instead explains the missing reports and offers **重新读取**; absence of reports never establishes zero physical GPUs. Filters remain local to the current browser session/page, are preserved during ordinary refresh of the same verified session, and reset on a failed read, logout, hidden-page session invalidation or a replacement session detected at the first session check (even for the same project); no query parameter or persistent browser storage is used.
5. From Dashboard use **查看需关注节点**, or click a Node in Clusters. Inspect Node evidence and its associated GPU reports; click a report name to inspect the raw quantities, source/version, owning Node UID and observation interval. **查看所属节点** is shown only for a unique exact same-snapshot owner (project, cluster, Node UID, name, source, versions and observation interval all match). Cross-links locate the destination's page without an additional API call. Dashboard/Clusters Node lists and associated/raw GPU reports use a compact labelled layout at narrow widths. Node status and diagnosis precede source identity while preserving evidence; wide evidence tables scroll horizontally within their own focusable region; use Tab and arrow keys to inspect wide rows. Passive same-snapshot timestamp repaints preserve horizontal position and row focus, whereas a new or denied snapshot never transfers a row index to a different observation. Closing Node details returns to its visible row. Filtered-out records and explicit navigation away from the selected page close the detail. Ordinary authorized refresh within the same verified session follows a unique matching Node identity or scoped GPU counter to its new page if it still satisfies the same filters; a changed/missing identity, ambiguous records, denial, session replacement or session invalidation clears the selection. No old rows are displayed while Live refresh is pending. No physical GPU state or free capacity is asserted.
6. Select **刷新数据**. Each browser request has a 35-second deadline (including response reading); a stalled request clears the pending state and allows recovery rather than locking the controls indefinitely. Login and logout are not automatically retried after a deadline; follow the explicit recovery guidance. A denied or unreachable upstream must clear previous results; the Live UI must not fall back to Demo data. A disposable-cluster administrator may deliberately revoke the reader's access to test this; restore only the original approved grant afterwards.
7. Select **退出**. The page clears results, and the previously authenticated API session must return 401 when replayed. The optional reference route remains separately configured.

"Console 会话" and "Node 清单读取" in the Live status strip report the
current browser read separately. A successful fenced read (even an empty
inventory) verifies both; a typed, session-fenced Kubernetes error verifies
only the session and reports a failed Node read. Generic failures, session
replacement, logout and invalidation withdraw any earlier positive check.
A failed session endpoint (including transport, invalid response, or an
identity change between fences) instead shows `Console 会话未确认`, leaves
both checks unconfirmed, discards observations and source diagnoses, and
offers a fresh read without suggesting Node preflight or RBAC changes.
HTTP 401 still directs users to login. On a typed source error, the browser provides the allowlisted diagnostic code and
the `-check-node-source` command suffix for the administrator; run it using the
same configured launch arguments on the Console host, then retry the browser
read. The browser never executes this CLI check or accepts cluster credentials.

The Console observation response is bounded to 1,000 records and 1 MiB;
a Node list may pass `-check-node-source` yet exceed this response limit
(for example, many configured resource names per Node). Both item and byte
limits return `OBSERVATION_TOO_LARGE` with no partial inventory. After the
same session fence, the UI shows `清单超过 Console 显示上限` and `清单超限`
rather than a Node connectivity or RBAC error. Verify that `-gpu-resources`
contains only the resource names needed for the read. Do not broaden
permissions or truncate responses to bypass this bound.

The browser's ordinary resource views render Node.status observations. From the
verified Live dashboard, **查看本机 GPU 引用（可选）** opens the GPUs page and
focuses the explicit **读取 GPU 引用** action above the resource-name groups,
even when the Node inventory is empty. Navigation alone does not query the
separately enabled API in section 6. The explicit read rereads the Node snapshot and requests the optional
summary within the same pre/post session fence. No automatic poll calls this
endpoint. The panel shows disabled/failed, unknown, stale or conflicting evidence
without counts; only a matched positive summary shows plugin-reference and
namespace Claim-reference counts. It is not a device list or free-capacity
calculation, and its scope is the operator-pinned binding, not a UI filter.
Results clear at the next automatic or manual inventory refresh, session
invalidation or logout. The panel explains that a new snapshot has not yet
had its references read; use the explicit action again if needed.
In a selected GPU report, **查看独立诊断入口** focuses the same optional read,
without starting it or passing the selected identity or filter. **返回 GPU 上报详情**
returns to the current verified selection only; a refresh that changes identity or
session removes the return action. The panel includes an explicitly expandable administrator guide with two static private-report
commands for an authorized NVIDIA host (Node-bound metrics or scoped Pod
references). Configure the independent collector and read-only scope using the
installed bundle README first; the Console never runs these commands, accepts
host credentials, imports the report or asserts a physical-device/Pod mapping.
This Live Console process does not mount `/api/v1/compute-pool`. That route
stays unmounted until a production authority resolver is configured and
verified. Do not treat `/api/v1/compute-pool` as a usable endpoint or promise
a resource-management operation from this preview.

Hosted Chromium tests exercise real browser/session/TLS behavior with a synthetic
Kubernetes API fixture; they do not replace the manual authenticated read
against your own authorized Kubernetes environment.

## 6. Optional: check GPU references on the same Linux node

The route is absent by default. Enable it only on the node being observed, with
an administrator-approved local kubelet PodResources socket and protected parent
directories. The current preview expects a root-owned kubelet socket peer. Do
not expose the socket over the network or loosen its permissions to make a check
pass.

Provision a **separate** short-lived read-only ServiceAccount credential. Give
it `get` on exactly the pinned Node (a ClusterRole using `resourceNames`), and
`list` on Pods only in the one bound namespace (a Role there). Do not reuse the
inventory token or copy it into a second file. Do not grant write, cluster-wide
Pod listing, or node access beyond the pinned Node. Obtain the Node UID from the
administrator-approved cluster context before startup, and recheck it after node
replacement.

Append these arguments to the launch command in section 3. Set the variables
from the intended deployment; they are shell variables expanded into flags,
not environment variables read by `ccp-console`. `GPU_REFERENCE_RESOURCE`
must also be in `-gpu-resources`.

```bash
-gpu-reference-enable \
-gpu-reference-node "$GPU_REFERENCE_NODE" \
-gpu-reference-node-uid "$GPU_REFERENCE_NODE_UID" \
-gpu-reference-namespace "$GPU_REFERENCE_NAMESPACE" \
-gpu-reference-resource "$GPU_REFERENCE_RESOURCE" \
-gpu-reference-token-file "$GPU_REFERENCE_TOKEN_FILE" \
-gpu-reference-socket /var/lib/kubelet/pod-resources/kubelet.sock
```

With references disabled, section 4 already requires HTTP 404 at
`/api/v1/gpu-references`. With references enabled, use the same verified
Console TLS origin and session from section 4: expect 401 before sign-in,
then request the route using the session's cookie jar before logging out.

```bash
curl -fsS --cacert "$work/console.crt" -b "$work/cookies" \
  "$origin/api/v1/gpu-references"
```

A successful response reports a state and only includes reference counts when
the evidence matches. The GPUs page's optional reference panel displays this
same bounded summary only after an explicit read; no physical GPU IDs, Pod
identities or credentials are shown. An unreachable or denied source fails closed (502); an
empty or uncertain result does not prove a device free. After logout, replaying
the old cookie must return 401 while the route is enabled. This is a read-only
reference view: it cannot grant capacity, schedule workloads or prove physical
GPU readiness.

## 7. Upgrade and rollback a local Console preview

This is a stop/start upgrade of the read-only local Console, not a database
migration, Kubernetes workload rollout or zero-downtime upgrade. Keep the
existing credential workspace, approved reader token file, TLS certificate/key,
and launch arguments outside both verified bundle directories.

1. Keep the old extracted bundle unchanged. Verify and extract the new archive
   into a separate version-specific directory using the trusted bundle
   verifier from its reviewed revision. For a signed preview use the pinned
   key and exact version/source verification in the bundle README.
2. Record the two absolute binary paths and compare both `--version` outputs
   with the independently reviewed identities. Do not copy the new executable
   over the old one. In a new terminal, use the exact approved launch options
   from section 3 with the **new binary** and append `-check-config` and then
   (as a separate invocation) `-check-node-source`. These checks do not bind the
   listener, so the old Console can remain running. If either fails, leave the
   old process, files and reader permissions unchanged; diagnose before retry.
3. Log out and stop the old process normally (Ctrl-C in its foreground
   terminal). Confirm it has exited before starting the new binary at the
   same loopback address with the same options and credential paths. Repeat
   the authenticated read and logout in section 4. A new process never
   inherits browser sessions; sign in again and discard any prior cookie jar.
4. If the new process fails startup or the authenticated read, stop it and
   repeat both preflight checks using the old binary and **current** approved
   credentials. Restart the old version only after these pass. Repeat section
   4. The rollback also requires a fresh login and must not restore an old
   token from a backup or grant broader access. Do not retry indefinitely or
   fall back to Demo data.
5. Retain the old verified version while evaluating the new one. When
   uninstalling a stopped version, remove only its exact extracted directory
   after confirming the path and any retention requirements. Do not remove
   the shared credential workspace or Helm reader while another installed
   version still uses them. On full retirement, follow the reader chart
   uninstall/credential revocation instructions and the cleanup below.

The Hosted signed-release contract rehearses this lifecycle using two
disposable distinct release identities derived from the same reviewed code,
an ephemeral signing key, actual installed binaries and a local HTTPS
Node-list fixture. It exercises failed preflight with the old process still
healthy, successful switch, stale-session rejection, token rotation,
rollback and isolated removal. It does not prove upgrade compatibility across
different historical versions, database rollback, production or physical GPU
readiness.

## 8. Repeatable test checks and cleanup

For source checkouts only (not needed to use the extracted bundle):

```bash
GOTOOLCHAIN=local go test -count=1 ./cmd/ccp-console ./internal/consoleauth ./internal/kubeinventory ./internal/consoleui
```

This uses the Go already selected on `PATH`. `TestKindInventoryLeastPrivilege` skips unless `CCP_KIND_INVENTORY_SMOKE=1`, so the command does not create a cluster. Source-level tests verify TLS 1.2 rejection, TLS 1.3 handshake, invalid TLS leaf, loopback-only listen, scoped Kubernetes reader behavior, login cookie, CSRF logout and revocation. **These tests do not establish a real cluster installation, physical GPU readiness, or independent security acceptance**; exact-head GitHub Go/race verification and a separate authorized reviewer are required before merge.

Hosted CLI Product Smoke also launches the verified, extracted Console binary
outside the source checkout against a disposable HTTPS Node-list fixture. A
real Chromium session checks sign-in, resource evidence, upstream denial,
withdrawal of old rows and details, manual refresh after atomic token
replacement, and logout. The fixture is not a Kubernetes cluster; this check
does not establish physical GPU readiness.

In the Console terminal, press Ctrl-C. A clean stop exits 0. If you applied the example RBAC, delete those objects while `kubectl` still points at that disposable cluster, then remove the private directory. Revoke any remaining token per cluster policy. Remove temporary browser trust and the test profile if you configured them. If the disposable cluster is already gone, skip `kubectl delete`.

```bash
kubectl delete -f "$work/reader.yaml"
rm -rf "$work"
```

If a TLS certificate is untrusted, fix the certificate/CA chain; never work around it by disabling verification. If observations return `UNKNOWN`, inspect source provenance and Node condition rather than assuming device availability. Physical GPU availability stays **UNKNOWN**. This preview cannot allocate or release devices.

Refs: [Console session security boundary](../security/CONSOLE-SESSION-V0.md), [synthetic Demo quickstart](DEMO-CONSOLE-QUICKSTART.md), [Issue #143](https://github.com/avaargsh/compute-control-panel/issues/143).

## Startup preflight results

Use the same verified binary and launch arguments from step 3. Run one
preflight at a time; neither opens the Console listener.

- `-check-config`: expect `console local configuration valid (no listener or Kubernetes request)`. This checks local inputs only, not Node permissions.
- `-check-node-source`: expect `console Node source read verified (no listener)` and `physical_gpu_verified=false`. A successful read is not physical GPU verification.
- Combining both modes exits 2 with `console -check-config and -check-node-source are mutually exclusive`. Unexpected positional arguments exit 2 with `console does not accept positional arguments`.
- Normal startup logs `console HTTPS listener bound`. Use the authenticated read in step 4 to verify the upstream source.

For source builds, select the Go version required by `go.mod` on `PATH`;
the Makefile uses `GOTOOLCHAIN=local`. For an extracted candidate, verify
`sha256sum -c SHA256SUMS` from the bundle root and use its binary in place.
