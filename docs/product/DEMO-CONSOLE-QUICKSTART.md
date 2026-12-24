# CCP v0.1 Demo Console — localhost-only product preview

**Status:** synthetic developer preview. The exact resource-type filter and linked diagnostics described below require an integrated candidate bundle or checkout containing those changes; a `main` checkout may differ. Not a production Console, not an authenticated browser session, not real Kubernetes device discovery, and not the separate opt-in React/Vite Console.

## Try the first three screens

For a verified extracted candidate bundle, run `bin/ccp-demo -addr 127.0.0.1:8081` from the bundle root. No Go toolchain or source checkout is needed.

For building from source, requirements: a locally installed Go toolchain matching `go.mod` (Go 1.27.0 or newer). GitHub Go validation pins Go 1.27.5 with `GOTOOLCHAIN=local`. No running Kubernetes cluster, GPU, PostgreSQL service, npm or cloud credentials are needed.

For source checkouts only, run from the repository root.

```bash
GOTOOLCHAIN=local go test ./internal/demoinventory ./cmd/ccp-demo
make demo
```

`make demo` is `go run ./cmd/ccp-demo -addr 127.0.0.1:8081`. Make uses the Go SDK on PATH without downloading a toolchain. If running without Make, use `GOTOOLCHAIN=local go run ./cmd/ccp-demo -addr 127.0.0.1:8081` for the same toolchain behavior. `make test` in the repository [README](../../README.md) is the broader race suite; PostgreSQL tests skip when `DATABASE_URL` is unset, so it is not the full GitHub Go validation job.

Open **http://127.0.0.1:8081** on the same machine. Use Dashboard / Clusters / GPUs in the sidebar and the Refresh button.

```bash
curl -fsS http://127.0.0.1:8081/api/v1/observations
```

The endpoint is **read-only synthetic Demo data**. The JSON is the same shape as the live observer contract (`data_mode`, `generated_at`, `items`, timestamps, resource identity, source and `reported_quantity`) and must always return `"data_mode":"demo"` and `"source":"synthetic/demo"`.

The standalone Demo process accepts **only** `127.0.0.1:<port>` listen addresses; it rejects `0.0.0.0`, wildcard and LAN addresses. It loads no credentials and does not mount any of the real Compute write APIs. Do **not** put the Demo process behind a public reverse proxy or treat the unauthenticated synthetic endpoint as a production auth design.

## User-visible scope

| Page | Shown | Not claimed |
|---|---|---|
| Dashboard | synthetic cluster count, Node count and Node-reported capacity grouped by exact extended resource name | true free GPUs, active usage or costs |
| Clusters | Node Ready, human-readable diagnostics, source reason, Node UID, project, source/resource version, original observation and expiry timestamps | actual fleet registration or remediation |
| GPUs | per-resource capacity/allocatable totals and raw Node reports with ownership UID (if reported), source evidence, freshness and UNKNOWN status | physical device UID, utilization or allocation/release evidence |

Different extended resource names (for example NVIDIA whole GPUs, MIG slices and Ascend resources) are deliberately not added together. The summary names even a single reported type. Select **查看明细** in a summary row to open GPUs with that exact type (or missing/invalid name), clear previous search/status filters and details, and start on page 1 without changing the full-snapshot totals. A resource-name total is shown only when all its reported records have valid, current timestamps; expired reports remain visible in the raw table but are not current totals. Missing reports are distinct from explicit zero.

On **GPUs**, the **GPU 上报数量核对** panel counts records where current Allocatable is lower than Capacity, where they are equal (including explicitly reported zero), or where the values cannot be compared. Use **查看差异记录** or **查看不可比较记录** to clear earlier filters and locate the matching reports, then open one report for ownership, source and observation evidence. The quantity-comparison filter can be combined with exact resource type, search, and status. Each difference uses exact integer arithmetic within one report, never across resource types; invalid names, missing/invalid quantities, reversed quantities or expired/unverified times are not comparable. A time expiry reclassifies the record without a request. These are counts of reports, not devices, failures, occupancy or free capacity. Live uses the same presentation only for the current verified snapshot; no extra endpoint or permission is involved.

Node UID identifies the reported Node object, not a physical device. The GPU row uses only the returned owning Node UID; if the source omits it, the UI shows that it is unreported, without guessing an identity from a name. Local expiry produces an explicit diagnosis while retaining the original source reason code. Each render evaluates freshness at a single browser-clock instant for metrics, filters, rows and details; an expiry crossed during rendering schedules an immediate repaint without an additional API request.

Dashboard previews at most 50 Node rows; Clusters and GPUs display 50 matching raw records per page. Search is case-insensitive and matches Node name or owning Node UID, cluster/project, extended resource name, original diagnosis code and source/resource version. In Clusters, combine it with the effective Node status filter (including all records needing attention). On GPUs, use **观察新鲜度** to distinguish current, unknown/invalid-time and expired observations; the device status remains explicitly unverified even for current observations. Neither the filter nor the current badge establishes device health. Combine these local filters and use Previous/Next or Clear filters. When results span multiple pages, Previous/Next also appear below the raw table with the same matching range. Bottom navigation preserves filters and moves focus/scroll to the new page of records; single-page results do not show redundant controls. On GPUs, **精确资源类型** selects an exact extended resource name from the current authorized observations, not a substring; it also offers missing/invalid names when observed. If the selected type disappears on refresh, the filter matches zero records until the type returns or the operator changes the selection. The matching count and the no-match message distinguish filtered-out records from a genuinely empty observation. Zero matches with existing data offer an inline **清除筛选** action that restores the list without another request. A verified empty Node/GPU snapshot instead explains the missing reports and offers **重新读取**; absence of reports never establishes zero physical GPUs. Filtering changes only the detail table, not the full-snapshot metrics or per-resource totals. It uses no API query parameters or persistent browser storage and resets on failed reads.

On narrow screens, Dashboard/Clusters Node lists, associated GPU reports and GPU records use the compact labelled layout without horizontal scrolling. Node status and diagnosis precede source identity; evidence and original timestamps remain visible. Wider evidence tables scroll horizontally inside their own panel. Tab can focus a nonempty table for keyboard scrolling; passive timestamp repaints preserve the current table position and focused row within the same snapshot. A new snapshot or denied read cannot inherit an index-based row focus. Closing Node details returns to the selected row.

Try the diagnostic path: the first Dashboard panel presents current Node attention counts by status. Select any nonzero category (unavailable, degraded, unknown or stale) to open exactly those Clusters records; zero categories are disabled, and categories are hidden when all observations are Ready. Choose **查看需关注节点**, which opens Clusters with the shared attention filter; when all Node observations are normal it instead offers **查看全部节点**. **查看 GPU 资源上报** opens the unfiltered GPU reports directly. Neither shortcut requires another source read, nor do normal Node observations establish GPU health. Click the synthetic Ascend Node to inspect identity and diagnosis, then its linked `huawei.com/Ascend910` report (8 / 6). In GPUs, click a raw record's resource name for detailed evidence and **查看所属节点** to return to its uniquely identified Node. A cross-page link locates the destination's correct 50-row page. Only explicit same-project, cluster, owner Node UID, name, source, versions and observation interval can establish the association; no match does not prove zero GPUs. Details close when filtered out or when the operator navigates away from their page. On refresh, a uniquely matched Node identity or scoped GPU counter (not a physical device) that still matches the filters follows its new page when records are inserted or reordered. Missing or ambiguous identity and changed ownership close it. The CPU Node's empty association is not proof of no GPUs.

All views are powered by the same in-memory `observation.Snapshot`. There is no separate Demo JSON schema. The browser refuses a payload marked as `live` or containing any non-synthetic source, and shows a failure rather than retaining a false green status.

## Why the frontend has no dependencies

This is a **small, isolated product-experience proof**, not the production frontend. It uses embedded static HTML/CSS/browser JavaScript so that a new contributor can try the three-screen experience using only `go run`, without npm installs or mock Kubernetes services.

The existing opt-in `web/` Console uses React + TypeScript + Vite and TanStack Query with project/session authentication on the Live path. See the [React preview bundle guide](../operations/REACT-PREVIEW-BUNDLE.md) for its explicit flag and installation. This page describes the legacy no-npm Demo; the React Console is a separate interface using the same observation contract. Do not copy this Demo server's lack of authentication into the production API.

## Verification / acceptance boundaries

The source-level commands and repository links below are for developers, not prerequisites for running an extracted candidate bundle.

- Local Go tests exercise Demo/Live schema parity, project isolation, source provenance, timestamp validity, read-only route behavior and loopback-only binding.
- GitHub CI runs gofmt, vet and the Go race suite. The separate Demo workflow checks `app.js` syntax and runs the rendering regressions. Run `node --test cmd/ccp-demo/app_test.cjs` to reproduce those regressions locally with Node.js 22 or newer, without installing npm packages. They simulate the DOM to verify missing versus reported-zero GPU quantities, incomplete and expired totals, exact integer sums, heterogeneous resource-name separation, detail pagination/filtering, and expiry/session transitions; they are not a full browser test.
- The CLI Product Smoke workflow also requires real Chromium against the verified, extracted Demo binary. It follows the attention-to-Node-to-GPU-to-owner diagnostic path, selects an exact resource type, checks the narrow layout and refreshes the filtered view. That is still synthetic-only installation acceptance, not physical GPU validation.
- Real kind/ServiceAccount L2 acceptance lives in [PR #141](https://github.com/avaargsh/compute-control-panel/pull/141).
- This preview does **not** demonstrate physical GPU discovery, reliable allocation evidence, model deployment or production metering.

The separate, opt-in authenticated live Console command is being reviewed in [PR #183](https://github.com/avaargsh/compute-control-panel/pull/183). For explicit loopback-only HTTPS and read-only Kubernetes setup, see [Live Console local quickstart](LIVE-CONSOLE-LOCAL-QUICKSTART.md). It is NOT the synthetic Demo process and is not production-approved.

## Next product increments

1. The read-only observation contract, Kubernetes reader and local kind acceptance (#139–#141) are integrated foundations.
2. Track the opt-in authenticated live Console and secure browser session in [#143](https://github.com/avaargsh/compute-control-panel/issues/143). Never mount the existing workload SPIFFE service-only handler directly as a browser auth flow.
3. Rebuild the three-screen preview as the real React console, keeping the observation wire contract and provenance/freshness rules.
4. Provide Helm and Demo Quickstart for an installed, authenticated v0.1 release.

The first UI should explain **why** a resource is UNKNOWN rather than claim that a green node condition proves physical GPU capacity.

## Troubleshooting

These checks are for the synthetic process started by `go run ./cmd/ccp-demo -addr 127.0.0.1:8081` or the extracted `bin/ccp-demo`. They do not start kind, PostgreSQL, or a live Console. For the separate Kind inventory procedure, see the [repository's Kind guide](https://github.com/avaargsh/compute-control-panel/blob/f69714346419ba73cd375514876956527bb4d37d/docs/testing/KUBEINVENTORY-KIND-L2.md). It is not included in the bundle and is not part of the Demo quickstart.

A positional argument is not a listen address. `bin/ccp-demo 127.0.0.1:8081`, `bin/ccp-demo -addr 127.0.0.1:8081 extra`, and `bin/ccp-demo -version extra` exit 2 with `demo does not accept positional arguments` and do not listen or print the version line. Pass the address only with `-addr`.

The process logs `CCP Demo stopped` and exits non-zero when startup fails. The `error` value is one of:

- `demo preview must bind explicitly to 127.0.0.1` — `-addr` is empty or the host is not exactly `127.0.0.1`. `0.0.0.0`, `localhost`, `[::]`, and LAN addresses are rejected. Curl from another machine cannot reach this bind; use the same machine.
- `demo preview listen port is invalid` — the port is not an integer from 0 through 65535.
- `listen tcp 127.0.0.1:8081: bind: address already in use` — something is already listening on the quickstart port. Stop that listener or choose another `127.0.0.1` port.

`GET /api/v1/observations` with any query string, including a bare `?`, returns HTTP 400 and the body `Query parameters are not supported in Demo mode`. `GET /api/v1/workloads` returns HTTP 404. This process does not mount workload, provider, host-session, or receipt handlers.

A usable observations response has `"data_mode":"demo"` and every item `"source":"synthetic/demo"`. If either differs, stop using that response. The preview does not report physical GPU readiness.

`go.mod` requires Go 1.27.0 or newer. GitHub Go validation pins Go 1.27.5 with `GOTOOLCHAIN=local` and does not download a toolchain. If `GOTOOLCHAIN=local go version` reports a release older than 1.27.0, install a matching release before `go run` or `go test`.
