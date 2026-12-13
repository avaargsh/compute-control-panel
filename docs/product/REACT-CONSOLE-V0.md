# CCP React Console V0

## Purpose

This workspace provides the React + TypeScript + Vite preview for read-only Dashboard, Clusters, GPUs and Setup pages; Workloads remains an explicitly unavailable view without a verified API contract. Demo and Live use the same observation view model and components, but separate entry points and source checks.

The existing Go-embedded Console remains the default UI. The React preview can now be built into separate opt-in Go binaries; it is not selected by Docker, the candidate bundle, or the Helm chart.

## Development

Install dependencies and run the unit suite:

    cd web
    npm ci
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

The development proxy forwards only /api/v1 to the configured loopback API and translates an exact same-origin loopback HTTPS mutation to the configured upstream Host/Origin. Requests with missing or hostile Origin, non-same-origin Fetch Metadata, or conflicting HTTP/1 Host and HTTP/2 authority are never translated into trusted mutations. The proxy rejects non-loopback targets, mismatched HTTP/HTTPS modes, URL credentials and non-root paths; upstream TLS verification stays enabled. If the local API certificate uses a private CA, set NODE_EXTRA_CA_CERTS before starting Node. Live mode refuses to start without a local TLS certificate and key. Do not expose the Vite development server to a network.

## Standalone opt-in binaries

With Go 1.27.5 and Node 22, install the exact lock once and build from the repository root:

    (cd web && npm ci && npm audit --audit-level=high)
    make build-react

This produces `bin/react/ccp-demo` and `bin/react/ccp-console` with the build identity and compiled frontend captured by `go:embed`. The generated `web/dist/` is not checked into source. A direct `go build -tags ccp_react` requires the built entry points and assets; a normal Go build does not require Node or the generated files. No Node, Vite server, runtime frontend directory, or external CDN is needed to run the binaries.

Start the Demo preview (synthetic, loopback-only):

    bin/react/ccp-demo -addr 127.0.0.1:8081 -ui-react

For Live, follow the [Live Console local quickstart](LIVE-CONSOLE-LOCAL-QUICKSTART.md) with the same TLS credentials, bcrypt verifier, read-only Kubernetes configuration and exact origin. Use `bin/react/ccp-console` and replace `-ui-enable` with `-ui-react`. Use `-check-config` first; the offline preflight validates the embedded handler without listening or contacting Kubernetes. Next replace it with `-check-node-source` to verify the configured read-only Node inventory through its TLS CA and scoped token, without binding the Console port. Stop on a nonzero exit; only after both checks succeed remove the preflight flag and start the browser login flow. A successful Node-source check reports counts with `physical_gpu_verified=false`, not physical device readiness. See the [React preview bundle](../operations/REACT-PREVIEW-BUNDLE.md) for the reason-code troubleshooting table. The React UI cannot be combined with `-ui-enable`. The Live GPU page offers an explicit, optional reference-read panel; the default React entry does not enable the reference endpoint. The native Linux candidate permits `-ui-react` with explicit `-gpu-reference-enable` only through the existing scoped reference configuration described in the Live Console quickstart (separate credential file, pinned Node name and UID, namespace, allowlisted resource and protected local kubelet socket). Offline configuration or Node-source preflight does not attest the reference source; enabled-source browser and deployment acceptance remain required. Do not broaden the Node-list reader or mount additional credentials into the default container or Helm reader. An unavailable endpoint (404) is not a zero count, and reference records are not physical devices. No fallback to another mode or UI is allowed if React is selected in an untagged binary. The Setup page displays the same deployment-side preflight sequence as a read-only checklist; it does not execute either CLI command or verify installation/RBAC completeness.

Omit `-ui-react` to keep the legacy Demo behavior or the Live API-only behavior; the Live legacy `-ui-enable` remains available in both builds. Regular `make build`, existing release packaging and chart defaults are unchanged. These are source-built previews, not signed release artifacts.

## Security and data semantics

- Browser requests use same-origin credentials, cache no-store and redirect error.
- The browser never reads the HttpOnly session cookie and never stores credentials, session IDs or CSRF tokens in local storage or session storage.
- Live observation reads are fenced by a session read before and after the API request; project and CSRF session identity must remain unchanged. Prior snapshot and project identity are withdrawn during revalidation, on errors, and on page hide. Restoring the page starts a fresh query; aborted reads cannot restore the previous snapshot.
- Login clears the password field at submission and does not put credential arguments in retained mutation state. Observation deadlines update display freshness independently of network polling.
- Login uses the existing server-side session endpoint. Logout obtains the server-issued CSRF token and sends X-CCP-CSRF.
- Demo and Live provenance are checked independently. The UI does not silently fall back from Live to Demo.
- UNKNOWN, STALE and quantity CONFLICT remain visible non-green states. Node.status Capacity and Allocatable are not presented as free GPUs, physical device identity or release proof.
- Duplicate logical resources reject the complete snapshot rather than silently selecting one record.

The original npm v3 lockfile was generated by CI for the pinned manifest. The current lock updates Vite to 7.3.8 and Vitest to 4.1.12 to clear known development-tool advisories; production dependency versions are unchanged. CI uses `npm ci`, blocks high/critical npm audit findings and checks that the lock does not change.

## Browser acceptance

After building, execute `node tests/browser-smoke.mjs /path/to/chromium` from `web/`. The React Console workflow runs this against the built Demo and Live assets with a disposable HTTPS fixture using an HttpOnly cookie, exact-origin login/logout and CSRF validation. It covers 401/403, session expiry, withdrawal on refresh/page hide, stale/unknown/conflicting records, duplicate rejection, explicit zero and 320/390/768/1440px layouts. The same Chromium run also starts the real Vite HTTPS development server with fixture-only CA trust, verifies proxy login/logout, and rejects missing, foreign, upstream-origin and same-site mutation requests. This is component-to-browser and development-proxy evidence. The workflow also builds the real Go Console process from the tested integration tree and passes its binary to this harness, which validates anonymous 401, Go-managed login, upstream permission failure and recovery, then waits for confirmed server-side logout before asserting 401. The separate Go acceptance below exercises the actual server handlers with built assets and strict CSP.

The same workflow also runs Chromium against the built assets mounted through `consoleui.ReactHandler` on the **actual** Go Demo and Live handlers. From the repository root after `npm run build` in `web/`:

    CCP_TEST_REACT_BROWSER=1 CCP_TEST_CHROME=/path/to/chromium \
      go test -p 1 -count=1 -timeout=120s -v ./cmd/ccp-demo ./cmd/ccp-console \
      -run '^TestReact(Demo|Live)ConsoleChromium$'

The static adapter selects only the Demo or Live entry at `/`, only approved built JavaScript/CSS assets, and delegates only the existing observation/login/session/logout endpoints as appropriate, plus the reference endpoint for an explicitly configured Live reference handler. Live requires the exact loopback TLS origin; static routes have the legacy CSP/no-store/nosniff/frame protection. No default listener or legacy UI changes.

The Go Demo test uses the existing synthetic reader. The Go Live test uses the real bcrypt administrator verification, HttpOnly Secure SameSite=Strict cookie, project-bound session, CSRF logout, observation projection and Kubernetes TLS/token adapter. The upstream Nodes remain a disposable HTTPS fixture. It verifies denied login, explicit zero, real dual-resource quantities, upstream denial and recovery without stale data, server-side logout, and expiration with a controlled server clock. The standalone binary gate runs both built commands in a disposable working directory with an empty PATH after moving `web/dist` away. It verifies untagged rejection, tagged default legacy Demo and API-only/legacy Live, config-only preflight, direct same-origin Demo and authenticated HTTPS Live in Chromium, upstream 403/recovery and server-confirmed logout. Server-clock expiry remains covered by the handler-level test, not the standalone process. No physical GPU, real cluster, installed Helm, or signed production package acceptance is claimed.

## Remaining delivery work

1. Integrate the opt-in React binaries with the candidate bundle and Docker build, including third-party license/SBOM evidence.
2. Extend Helm installation and upgrade smoke to verify the packaged React assets and existing read-only ServiceAccount scope.
3. Complete feature parity (including GPU references) and an independent security review before promoting the UI from preview to a packaged product.

## Unsigned standalone installation candidate

From a clean native Linux checkout with no `bin/react` or `web/dist`:

    bash scripts/package-react-preview.sh

This opt-in packager reinstalls the npm lock, builds the two tagged commands,
collects Go and Vite-observed npm legal texts and scoped CycloneDX evidence,
then creates the preview archive and outer checksum under `dist/`. Verify using
the independent SHA and digest from CI as described in
[React preview bundle](../operations/REACT-PREVIEW-BUNDLE.md). This is separate
from the existing five-command candidate and signed-release pipeline.
