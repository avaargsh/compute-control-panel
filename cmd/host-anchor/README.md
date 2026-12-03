# Host Revocation Anchor Authority

This command runs the independent CRL anchor signer. It is intentionally separate from the main CCP API and the HostSession runtime.

## Required environment

- `CCP_HOST_ANCHOR_DATABASE_URL`: PostgreSQL URL using `sslmode=verify-full`, an absolute `sslrootcert`, and the dedicated `ccp_host_crl_publisher` login.
- `CCP_HOST_ANCHOR_CREDENTIAL_DIR`: absolute protected Linux directory.
- `CCP_HOST_ANCHOR_SCOPE`: deployment-specific signed anchor scope.
- `CCP_HOST_ANCHOR_LISTEN_ADDR`: explicit IP:port for the TLS 1.3 mTLS signing listener.
- `CCP_HOST_ANCHOR_HEALTH_ADDR`: separate loopback IP:port for local liveness only.

## Credential directory

The directory contains exactly these required inputs:

| File | Purpose | Permissions |
|---|---|---|
| `host-ca.pem` | Host CRL issuer CA bundle | 0644 or stricter |
| `anchor-private.pem` | Independent Ed25519 anchor signing key (PKCS#8) | 0600 or 0400 |
| `tls-cert.pem` | Authority HTTPS server certificate | 0644 or stricter |
| `tls-key.pem` | Authority HTTPS server private key | 0600 or 0400 |
| `client-ca.pem` | Runtime mTLS client CA bundle | 0644 or stricter |
| `client-leaf.sha256` | Exact authorized runtime leaf SHA-256, hex | 0644 or stricter |

The final directory and files must be owned by root or the service UID, must not be group/world writable, and must not be symlinks. Private keys must not be group/world accessible. Ancestor path and mount namespace integrity remain operator responsibilities.

The process verifies the actual PostgreSQL login and effective permissions before binding. It never grants database privileges or creates credentials. Health is served only on the loopback listener and reports process liveness, not database readiness.

Build and run:

```bash
go build -o host-anchor ./cmd/host-anchor
./host-anchor
```

Independent deployed-process, container, Helm, real network partition and production database acceptance are not yet established.
