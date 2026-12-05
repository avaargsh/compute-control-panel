# Live Console local Docker preview (Linux only)

This image is separate from the unauthenticated synthetic Demo. It contains
only the Live Console executable, runs non-root, and still accepts only
`127.0.0.1:<port>`. It is not a Kubernetes server deployment, public ingress,
or signed production image. The default command validates configuration and
fails closed if credentials are absent.

Build from a clean, reviewed commit with a local Linux Docker Engine:

```bash
revision="$(git rev-parse HEAD)"
git archive "$revision" | docker build -f Dockerfile.console \
  --build-arg "CCP_SOURCE_REVISION=$revision" -t ccp-console:local -
docker run --rm --network none ccp-console:local --version
```

Use the [Live Console guide](../product/LIVE-CONSOLE-LOCAL-QUICKSTART.md)
and Helm reader chart to provision a verified API HTTPS origin, a dedicated
short-lived Node-list token, a local TLS certificate/key, and an admin bcrypt
verifier. Keep only those five files in a private directory (0600 files, 0700
directory); never mount the administrator kubeconfig or the Docker socket.
On an authorized Linux rootful Docker host, run as the non-root owning user:

```bash
test "$(id -u)" != 0
docker run --rm --network host --user "$(id -u):$(id -g)" \
  --read-only --cap-drop ALL --security-opt no-new-privileges \
  --mount "type=bind,src=$credentials,dst=/credentials,readonly" \
  ccp-console:local -addr 127.0.0.1:8443 \
  -tls-cert /credentials/console.crt -tls-key /credentials/console.key \
  -admin-user admin -admin-bcrypt-file /credentials/admin.bcrypt \
  -tenant "$TENANT_ID" -project "$PROJECT_ID" -cluster "$CLUSTER_ID" \
  -kube-api "$KUBE_API" -kube-ca /credentials/ca.pem \
  -kube-token-file /credentials/node.token -gpu-resources nvidia.com/gpu -ui-enable
```

Set `credentials` to the absolute private directory path, and the remaining
variables to administrator-approved values before running. The certificate
must have a 127.0.0.1 IP SAN and be trusted by the local client. Append
`-check-node-source` instead of `-ui-enable` for the non-listening preflight.
Rotate credentials by atomically replacing the token in the mounted directory,
not by mounting a single file. Stop the process and revoke credentials when
finished. Host networking is required for this local Linux preview; do not use
port publishing or widen the listen address. Rootless/Desktop/network namespace
behavior is not verified. No remote or physical GPU readiness claim.
