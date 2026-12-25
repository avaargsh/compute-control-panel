---
name: ccp
description: Install, check, run and verify a fixed Compute Control Panel (CCP) local synthetic Demo, or locate the authorized read-only live cluster workflow. Use when asked to try CCP, inspect its inventory, diagnose local setup, or validate an installation.
---

# CCP

Start with [README](../../README.md). Establish the goal, OS/architecture,
trusted source revision or published release, and whether the task is synthetic
Demo or explicitly authorized Live Console. Do not treat a candidate as a
production release.

## Local Demo

1. Work in a private, isolated directory. For the source path, check
   `bash scripts/doctor.sh --json` from the checkout. See
   [diagnostic contract](../../docs/operations/AGENT-QUICKSTART.md).
2. For the React Demo, use the matching trusted [React preview bundle guide](../../docs/operations/REACT-PREVIEW-BUNDLE.md).
   The [verified fixed preview](../../docs/operations/REACT-PREVIEW-BUNDLE.md#verified-fixed-preview)
   records the accepted Linux/amd64 archive, exact source, separate ZIP and
   inner digests, and expiry. If GitHub download is inaccessible or expired,
   use its pinned public-source fallback; the older screenshot evidence is
   not the current download. For a fresh trusted checkout containing
   the source first-run entry, run `python3 -B scripts/react-first-run.py
   --expect-source "$trusted_source_sha"` after selecting the exact full SHA.
   The result contains the verified Demo receipt and stops its own process;
   use its explicit start command for interactive use. The
   separate [five-binary candidate guide](../../docs/operations/CANDIDATE-BUNDLE.md)
   applies to the non-React bundle. Do not confuse these archives. Verify the archive and adjacent sidecar with the trusted
   source verifier, full source SHA and independently obtained archive SHA-256.
   Extract to a fresh operator-owned directory; compare `bin/ccp-demo --version`
   to the verified revision. For a source build, use the actual README commands
   in a clean checkout, not a made-up release or an unpinned download.
3. Start the verified React binary with `bin/ccp-demo -addr 127.0.0.1:0 -ui-react`;
   omit `-ui-react` for the original candidate. Keep its
   process ID and actual printed loopback URL; never expose it on a public port.
4. From the trusted source checkout run
   `python3 -B scripts/verify-demo.py --json --origin "$origin"`, using the
   exact printed URL. Report version, verification status, receipt digest,
   node/report counts and access URL. This verifies synthetic records only.
5. If asked to stop, stop only the process you started and check it exited.
   Do not delete an existing installation or unrelated resources.

## Diagnostics and limits

- `PORT_IN_USE`: select an OS-assigned loopback port for this Demo; do not
  stop another process. Re-run the business verification.
- `PORT_UNKNOWN`, missing required dependencies, or ambiguous ownership:
  do not guess. Explain the specific blocker. Install trusted prerequisites
  only within the user's existing authorization.
- Optional dependencies are not required for the synthetic Demo. Do not
  automatically change credentials, trust settings, RBAC or network policy.
- For live inventory use the [Live Console guide](../../docs/product/LIVE-CONSOLE-LOCAL-QUICKSTART.md)
  with the user's explicit cluster scope and credentials. Never claim physical
  GPU availability, workload admission, or production acceptance from Demo data.
- See the [troubleshooting guide](../../docs/operations/TROUBLESHOOTING.md) for stable diagnostic codes and safe next steps.
- See the [CLI reference](../../docs/operations/CLI-REFERENCE.md) for actual
  flags. Do not run cleanup, migration or provider smoke commands as remediation.
