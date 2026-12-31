# Actual CCP React Console screenshots

These eight unmodified PNGs come from real Chromium acceptance in the
[successful main React Console CI run](https://github.com/avaargsh/compute-control-panel/actions/runs/51565588913).
They show resource reports, not physical GPU inventory, free capacity,
utilization or production device health.

- Tested source: `ae01de403ecfd5811008bfb0ba09244f231a2b09`
- Tested source tree: `2372798f4032836b40984390ef9e02d5d998c840`
- Browser evidence artifact: `17759798501` (historical CI retention until
  2026-12-31 10:31 UTC).
- Original wrapper ZIP SHA-256:
  `0832396c556c1f5922d0b10286a085c3acb1e85d5e2b4d20521cefffffaf4c44`.

The screenshots and original Linux/amd64 preview share the tested source.
They are retained here regardless of Actions artifact retention. The newer
source-install pin includes the dev-only WebSocket lockfile security fix
([#369](https://github.com/avaargsh/compute-control-panel/pull/369)); all five
built React asset files matched the earlier source byte-for-byte. These
images retain their original capture provenance, not the newer revision. The
per-image checksums are in [SHA256SUMS](SHA256SUMS); verify them with
`sha256sum -c SHA256SUMS` from this directory. The source-only installation is documented in the
[React preview bundle guide](../../operations/REACT-PREVIEW-BUNDLE.md).
The Demo uses explicitly synthetic observations; the Live lane uses an
isolated, authenticated HTTPS Node-inventory fixture, not a physical cluster.
The separate real Kind reader acceptance is reported in the same CI run.

## Synthetic Demo

### Desktop

![Synthetic GPU resource reports, light, 1440 px](demo-light-gpus-1440.png)

![Synthetic GPU resource reports, dark, 1440 px](demo-dark-gpus-1440.png)

### Mobile

The page is vertically scrollable. Wide reports scroll inside their own
labelled table region.

![Synthetic Demo, light, 390 px](demo-light-gpus-390.png)

![Synthetic Demo, dark, 390 px](demo-dark-gpus-390.png)

## Authenticated Live (HTTPS fixture)

These are actual read-only Live browser views backed by the isolated
inventory fixture. They do not establish physical GPU identity or health.

![Live GPU resource reports, light, 1440 px](live-light-gpus-1440.png)

![Live GPU resource reports, dark, 1440 px](live-dark-gpus-1440.png)

![Live fixture, light, 390 px](live-light-gpus-390.png)

![Live fixture, dark, 390 px](live-dark-gpus-390.png)
