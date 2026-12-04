# CCP visual pilot (issue #274)

This opt-in Midscene Test suite is limited to the local, synthetic, read-only
`ccp-demo` executable. It does not establish live GPU, authorization, deployment,
or release acceptance. Existing Chromium/CDP and API tests remain authoritative.

1. From the repository root, run `go run ./cmd/ccp-demo -addr 127.0.0.1:8081`
   in a separate terminal in an isolated environment with no production services.
2. In a disposable checkout, cd to `tests/midscene`. Use Node 22.12+.
   Install mutually compatible reviewed versions of `@midscene/test`,
   `@midscene/web`, and `playwright` using npm --save-exact; retain the generated
   lockfile for repeat runs. Dependency resolution and lockfile are pending in
   this draft; do not interpret it as a reproducible CI gate.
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
The separate CI workflow checks syntax and boundary tests only, not the visual
model or the actual browser. Browser-level network isolation is not a substitute
for an isolated execution environment; never point the pilot at live services.
