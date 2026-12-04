# CCP React Console V0

## Purpose

This workspace starts the React + TypeScript + Vite implementation for the three read-only product pages: Dashboard, Clusters and GPUs. Demo and Live use the same observation view model and components, but separate entry points and source checks.

The existing Go-embedded Console remains the packaged UI in this increment. The Vite workspace is a development and build target; it is not yet embedded in the Go binary or selected by the Helm chart.

## Development

Install dependencies and run the unit suite:

    cd web
    npm install
    npm test
    npm run typecheck
    npm run build

### Demo

Start the existing loopback-only Demo API on 127.0.0.1:8081, then run:

    cd web
    npm run dev

Open the Vite URL. The Demo entry point requires data_mode=demo and source=synthetic/demo; a Live payload is rejected.

### Live

Start the existing opt-in HTTPS ccp-console API on 127.0.0.1:8443 using its normal TLS, administrator verifier, trusted tenant/project and read-only Kubernetes inventory configuration. Do not enable a public listener.

Run Vite with a certificate valid for 127.0.0.1:

    cd web
    CCP_CONSOLE_MODE=live \
    CCP_API_TARGET=https://127.0.0.1:8443 \
    CCP_DEV_TLS_CERT=/path/to/127.0.0.1.crt \
    CCP_DEV_TLS_KEY=/path/to/127.0.0.1.key \
    npm run dev -- --open /live.html

The development proxy forwards only /api/v1 to the configured loopback API and rewrites the upstream Origin to that exact HTTPS origin. The proxy rejects non-loopback targets, mismatched HTTP/HTTPS modes, URL credentials and non-root paths; upstream TLS verification stays enabled. If the local API certificate uses a private CA, set NODE_EXTRA_CA_CERTS before starting Node. Live mode refuses to start without a local TLS certificate and key. Do not expose the Vite development server to a network.

## Security and data semantics

- Browser requests use same-origin credentials, cache no-store and redirect error.
- The browser never reads the HttpOnly session cookie and never stores credentials, session IDs or CSRF tokens in local storage or session storage.
- Live observation reads are fenced by a session read before and after the API request; project and CSRF session identity must remain unchanged.
- Login uses the existing server-side session endpoint. Logout obtains the server-issued CSRF token and sends X-CCP-CSRF.
- Demo and Live provenance are checked independently. The UI does not silently fall back from Live to Demo.
- UNKNOWN, STALE and quantity CONFLICT remain visible non-green states. Node.status Capacity and Allocatable are not presented as free GPUs, physical device identity or release proof.
- Duplicate logical resources reject the complete snapshot rather than silently selecting one record.

## Remaining delivery work

1. Commit and review the generated npm lockfile, then switch CI from npm install to npm ci.
2. Add real browser E2E for login, logout, 401/403, expired sessions, stale observations, duplicate/conflicting records and responsive layouts.
3. Build the Vite assets into the Go embedded asset pipeline without exposing a second listener or changing the default service route boundary.
4. Extend the Helm installation and upgrade smoke to verify the packaged React assets and the existing read-only ServiceAccount scope.
5. Complete a security review before promoting this UI from development preview to a packaged product.
