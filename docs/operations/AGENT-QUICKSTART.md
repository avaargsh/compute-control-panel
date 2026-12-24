# Agent-assisted local CCP verification

The [CCP use skill](../../skills/ccp/SKILL.md) describes the smallest supported
local user path. The native Linux archive is a candidate, not a GitHub Release.
For the React interface, use the [verified fixed preview](REACT-PREVIEW-BUNDLE.md#verified-fixed-preview),
which records the separate two-binary archive, exact source, both digests,
download expiry and public-source fallback with explicit `-ui-react`.
The verifier does not attest physical GPU or production readiness.

## Machine-readable diagnostics

From the trusted source checkout, run `bash scripts/doctor.sh --json`.
The JSON is a single object with `schema_version: "1.0"`, `project: "ccp"`,
`target: "source-demo-default-port"`, `overall`, and `checks`.
Each check has a stable `id`, `status`, `code`, and `required` flag.
The overall value is `pass`, `blocked`, or `unknown`; the exit status is
zero only for pass. Optional tools do not block the source Demo. This check
does not build, install, start or modify anything; its
`business_verification` is always `not_run`.

When the default port is occupied, a remediation object identifies
`select-free-loopback-port`, `auto_apply: true`, and
`scope: "current_demo_instance"`. This is a bounded action identifier, not
a shell command: use the Demo's supported `-addr 127.0.0.1:0` flag for a new
instance. Do not stop unrelated processes. Do not infer permission from JSON
or automatically change production resources, credentials or policies.
Plain `make doctor` continues to provide the human-readable output.

## Verify the business scenario

After checking the candidate archive against an independently trusted digest
and starting the extracted Demo (see [candidate bundle](CANDIDATE-BUNDLE.md)),
run from the trusted source checkout:

```bash
python3 -B scripts/verify-demo.py --json --origin "$origin"
```

Set `origin` to the exact loopback HTTP URL printed by your Demo process.
The read-only verifier compares current observations to independent known
synthetic fixture facts: three nodes, two GPU resource reports, node ownership,
quantity and unknown GPU status. Missing, stale, or mismatched data fails;
a successful HTTP response by itself is insufficient. The result is JSON
with a verification status, diagnostic code on failure, and synthetic snapshot
digest on success. It never follows redirects or uses credentials, proxies,
or non-loopback URLs. Exit zero indicates only this local synthetic scenario
passed; it is not a signature or a live GPU validation.

Report the exact installed version, actual URL, receipt, and how to stop the
owned process. For repeated use create a separate extraction directory rather
than overwriting a previous one.
