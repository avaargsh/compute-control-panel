# CCP React Console — unsigned local preview

This separate native Linux bundle contains only **ccp-demo** and **ccp-console**
with embedded React assets. It does not replace the five-binary CCP candidate,
does not deploy Kubernetes components, and is not a signed release. The default
legacy UI/API-only behavior is unchanged; use `-ui-react` explicitly.

## Verify before extracting

Obtain the archive and adjacent `.sha256` from the successful React Console CI
run. Record the trusted **test merge SHA** and **archive SHA-256** from that run's
verification log independently of the downloaded archive. The checksum is not a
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
Kubernetes, credentials or GPU hardware are necessary.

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

Replace every placeholder with your actual authorized configuration. Remove
`-check-config` to listen, then open https://127.0.0.1:8443. Do not combine
`-ui-react` with `-ui-enable` or `-gpu-reference-enable`. No Live-to-Demo fallback.

## Evidence boundaries

BUILD-INFO binds source revision, native architecture, toolchain, npm lock
digest and build date. The two legal collections contain linked Go module /
toolchain documents and the Vite-observed locked runtime npm package legal texts,
plus conservative Vite distribution legal text for generated helpers. SBOM.cdx.json
is scoped CycloneDX 1.6 evidence for the two Go binaries, linked modules, observed
npm packages, helper attribution and embedded build asset hashes. Its composition
is incomplete: it is not a full build dependency or OS inventory, security or
legal approval, a signature, or physical GPU readiness evidence. No deployment,
allocation, GPU References parity, real cluster or production acceptance is claimed.
