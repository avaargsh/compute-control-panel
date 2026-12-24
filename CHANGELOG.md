# Changelog

Notable user-facing changes are recorded here. This is an unreleased development
baseline, not a GitHub Release or production acceptance report. See the
[README](README.md) and [candidate installation guide](docs/operations/CANDIDATE-BUNDLE.md)
for current installation options.

## [Unreleased]

**Scope and limitations.** The pre-release control plane does not implement a
custom scheduler. Kubernetes, Kueue, device plugins/DRA and Providers remain
authoritative. The default listener does not mount workload, provider, host-session, or receipt handlers;
the separately opt-in native batch service is restricted to configured,
authorized development scenarios. The read-only Live Console and synthetic
Demo bind to loopback and are not a production API. DRA receipt ingestion can
persist evidence; it does not release devices. Release preflight is a read-only evidence check.
This changelog does not claim physical GPU readiness.

**Baseline.** [#264](https://github.com/avaargsh/compute-control-panel/pull/264) integrated the v0.1 delivery candidate into main.
Changes below reflect merged work through
[`5b79e7a`](https://github.com/avaargsh/compute-control-panel/commit/5b79e7a65ccee90e0b8b3883225bb018d6c1c421);
unmerged work is excluded. See [technical documentation](docs/README.md) for
the detailed architecture, contracts and original acceptance boundaries.

### Added

- Run a synthetic localhost Demo, or opt into the authenticated read-only Live Console. Native candidate archives and source-bound packaging are available ([#264](https://github.com/avaargsh/compute-control-panel/pull/264)).
- Opt-in bounded native batch development service: durable create/delete intent, administrator-defined task classes, isolated Job lifecycle and explicit authorization ([#356](https://github.com/avaargsh/compute-control-panel/pull/356), [#357](https://github.com/avaargsh/compute-control-panel/pull/357), [#358](https://github.com/avaargsh/compute-control-panel/pull/358), [#359](https://github.com/avaargsh/compute-control-panel/pull/359), [#360](https://github.com/avaargsh/compute-control-panel/pull/360)).
- Machine-readable local environment diagnosis and synthetic Demo verification, including candidate installation and stop instructions for coding agents ([#294](https://github.com/avaargsh/compute-control-panel/pull/294)).

### Changed

- Refresh the React resource console with accessible light/dark/system themes, responsive GPU report tables, readable Chinese labels and clearer status evidence; actual Chromium, embedded install and isolated Kubernetes reader acceptance passed ([#364](https://github.com/avaargsh/compute-control-panel/pull/364)).

- Authorized workload reads expose observed native queue/admission/cancellation state instead of treating the journal as physical execution evidence ([#363](https://github.com/avaargsh/compute-control-panel/pull/363)).

### Security

- Keep native service operations bound to the configured task class, authenticated identity and exact authorization; default API remains separate ([#356](https://github.com/avaargsh/compute-control-panel/pull/356), [#357](https://github.com/avaargsh/compute-control-panel/pull/357), [#359](https://github.com/avaargsh/compute-control-panel/pull/359), [#360](https://github.com/avaargsh/compute-control-panel/pull/360)).
- Add product feedback and safe security-reporting guidance; do not disclose credentials or sensitive cluster information in public issues ([#289](https://github.com/avaargsh/compute-control-panel/pull/289)).

### Fixed

- Reconcile Kueue admission and cancellation with quota release; fence ResourceFlavor placement for GPU-shaped development jobs ([#361](https://github.com/avaargsh/compute-control-panel/pull/361), [#362](https://github.com/avaargsh/compute-control-panel/pull/362)).

### Documentation

- Document every Linux CLI help surface and the agent-assisted install/diagnose/verify workflow with real commands ([#294](https://github.com/avaargsh/compute-control-panel/pull/294)).
- Link the user-facing feedback forms and report the limits of pre-release support ([#289](https://github.com/avaargsh/compute-control-panel/pull/289)).
