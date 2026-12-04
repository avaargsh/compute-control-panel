# CCP visual pilot (issue #274)

This opt-in Midscene Test suite is limited to the local, synthetic, read-only
`ccp-demo` executable. It does not establish live GPU, authorization, deployment,
or release acceptance. Existing Chromium/CDP and API tests remain authoritative.

1. From the repository root, run `go run ./cmd/ccp-demo -addr 127.0.0.1:8081`
   in a separate terminal in an isolated environment with no production services.
2. In a disposable checkout, cd to `tests/midscene`. Use Node 22.12+.
   The direct dependencies are pinned in package.json (Midscene 1.19.0,
   Playwright 1.58.2). The dependency-resolution job produces a candidate
   package-lock.json artifact for review. Until a reviewed lockfile is committed,
   this is not a fully reproducible installation. To reproduce the candidate:
   `npm install --package-lock-only --ignore-scripts --no-audit --no-fund --engine-strict`.
   Verify the reviewed candidate digest with `sha256sum -c package-lock.sha256`.
   Then run `npm ci --ignore-scripts --no-audit --no-fund --engine-strict` and
   `npm run nodes` to check SDK registration. Do not treat registration as execution.
3. Run `npx playwright install chromium`. Export the four MIDSCENE_MODEL_*
   environment variables required by the config, using an approved model endpoint.
   Do not put keys into the repository, logs or reports.
4. Run `npx --no-install midscene-test` from this directory.
   Review the visual HTML report and the machine-readable outcomes.
   Repeat each case ten times with a fresh process; report failures and not-run
   counts separately, never substitute static checks for model execution.
5. Run the existing repository demo rendering and Chromium acceptance checks
   independently. Keep the visual results advisory, not a release gate.

Screenshots contain synthetic data but review reports before sharing.
No external hardware or production credentials should be connected.
See https://www.midscenejs.com/midscene-test/overview .

## Model-independent verification

From the repository root:

    node --check tests/midscene/midscene.config.mjs
    node --test tests/midscene/demo-boundary.test.mjs

The boundary tests verify exact local Demo GET URLs and reject unknown paths,
other origins, query strings, mutations, credentials and malformed URLs.
The visual cases also invoke `ccp.verifyPage` for independent DOM assertions
of the active navigation, page title, data readiness and synthetic-only warning.
The CI workflow checks syntax, request boundaries, SDK registration and real
Chromium navigation against a freshly built synthetic Go Demo, including negative
checks and per-step screenshot artifacts. It does not invoke the visual model. Browser-level network isolation is not a substitute
for an isolated execution environment; never point the pilot at live services.
