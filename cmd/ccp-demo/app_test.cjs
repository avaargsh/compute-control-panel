const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { test } = require("node:test");
const vm = require("node:vm");

const app = fs.readFileSync(path.join(__dirname, "../../internal/consoleui/assets/app.js"), "utf8");

class Element {
  constructor() {
    this.children = [];
    this.classList = { add() {}, remove() {}, toggle() {} };
  }
  append(child) { this.children.push(child); }
  replaceChildren() { this.children = []; }
  setAttribute() {}
  removeAttribute() {}
  addEventListener(type, handler) { this[type] = handler; }
}
function text(element) {
  return [element.textContent, ...element.children.flatMap(text)].filter(value => value !== undefined);
}

async function preview(items) {
  const ids = new Map();
  const get = (id) => {
    if (!ids.has(id)) ids.set(id, new Element());
    return ids.get(id);
  };
  const gpus = new Element();
  gpus.dataset = { page: "gpus" };
  // Run the actual embedded JS, including its first fetch and tab listener.
  const context = vm.createContext({
    document: {
      getElementById: get,
      createElement: () => new Element(),
      querySelectorAll: () => [gpus],
      addEventListener() {},
    },
    Node: Element,
    fetch: async () => ({
      ok: true,
      json: async () => ({ data_mode: "demo", items, generated_at: "2026-11-25T00:00:00Z" }),
    }),
    setTimeout: () => {},
    clearTimeout: () => {},
  });
  await vm.runInContext(app, context, { filename: "app.js" });
  const dashboard = text(get("view"));
  gpus.click();
  return { dashboard, gpus: text(get("view")), readSnapshot: vm.runInContext("readObservationSnapshot", context), login: vm.runInContext("liveLogin", context), logout: vm.runInContext("liveLogout", context) };
}

function quantity(capacity, allocatable = capacity) {
  return {
    source: "synthetic/demo",
    resource: { kind: "NodeGPUResource", name: "demo-node/example.com/gpu" },
    reported_quantity: { resource_name: "example.com/gpu", capacity, allocatable },
  };
}

function metric(page, title) {
  const label = page.indexOf(title);
  assert.notEqual(label, -1, `missing metric: ${title}`);
  return page[label + 1];
}

test("missing GPU reports are distinguishable from explicitly reported zero", async () => {
  const absent = await preview([]);
  assert.equal(metric(absent.dashboard, "GPU 资源上报容量"), "未上报");
  assert.equal(metric(absent.gpus, "Node 上报 Capacity"), "未上报");
  assert.equal(metric(absent.gpus, "Node 上报 Allocatable"), "未上报");
  const zero = await preview([quantity("0")]);
  assert.equal(metric(zero.dashboard, "GPU 资源上报容量"), "0");
  assert.equal(metric(zero.gpus, "Node 上报 Allocatable"), "0");
});

test("an incomplete GPU report never becomes a misleading partial total", async () => {
  const result = await preview([quantity("4", "3"), quantity("bad", "2")]);
  assert.equal(metric(result.dashboard, "GPU 资源上报容量"), "数据不完整");
  assert.equal(metric(result.gpus, "Node 上报 Capacity"), "数据不完整");
  assert.equal(metric(result.gpus, "Node 上报 Allocatable"), "5");
  assert.equal(result.gpus.includes("bad"), false);
});

test("reported GPU quantities are summed without rounding", async () => {
  const result = await preview([quantity("9007199254740993"), quantity("2", "0")]);
  assert.equal(metric(result.dashboard, "GPU 资源上报容量"), "9007199254740995");
  assert.equal(metric(result.gpus, "Node 上报 Allocatable"), "9007199254740993");
});

async function transitions({ observedIn = 0 } = {}) {
  let now = Date.parse("2026-11-25T00:00:00Z");
  let result = "success";
  let reads = 0;
  const timers = new Map();
  let nextTimer = 0;
  const ids = new Map();
  const get = (id) => {
    if (!ids.has(id)) ids.set(id, new Element());
    return ids.get(id);
  };
  const events = new Element();
  const clusters = new Element();
  clusters.dataset = { page: "clusters" };
  class Clock extends Date {
    static now() { return now; }
  }

  await vm.runInNewContext(app, {
    Date: Clock,
    Node: Element,
    document: {
      getElementById: get,
      createElement: () => new Element(),
      querySelectorAll: () => [clusters],
      addEventListener: events.addEventListener.bind(events),
      visibilityState: "visible",
    },
    fetch: async () => {
      reads++;
      if (result === "failure") return { ok: false };
      return {
        ok: true,
        json: async () => ({
          data_mode: "demo",
          generated_at: new Date(now).toISOString(),
          items: [{
            source: "synthetic/demo",
            status: "AVAILABLE",
            observed_at: new Date(now + observedIn).toISOString(),
            expires_at: new Date(now + 1000).toISOString(),
            resource: { kind: "Node", name: "fixture-node" },
          }],
        }),
      };
    },
    setInterval: () => {},
    setTimeout: (fn, ms) => { timers.set(++nextTimer, { fn, time: now + ms }); return nextTimer; },
    clearTimeout: (id) => { timers.delete(id); },
  }, { filename: "app.js" });

  clusters.click();
  return {
    view: () => text(get("view")),
    readCount: () => reads,
    timers: () => timers.size,
    advance: (ms, run = true) => {
      now += ms;
      if (!run) return;
      for (const [id, timer] of [...timers]) {
        if (timer.time <= now) {
          timers.delete(id);
          timer.fn();
        }
      }
    },
    resume: () => events.visibilitychange?.(),
    refresh: async (next) => { result = next; await get("refresh").click(); },
  };
}

test("healthy observation becomes stale at its expiry without an HTTP request", async () => {
  const ui = await transitions();
  assert.equal(metric(ui.view(), "Ready 节点"), "1");
  ui.advance(999);
  assert.equal(metric(ui.view(), "Ready 节点"), "1");
  ui.advance(1);
  assert.equal(metric(ui.view(), "Ready 节点"), "0");
  assert.equal(ui.view().includes("观察过期"), true);
  assert.equal(ui.readCount(), 1);
});

test("a future observation stays unknown until its start time", async () => {
  const ui = await transitions({ observedIn: 500 });
  assert.equal(metric(ui.view(), "Ready 节点"), "0");
  ui.advance(499);
  assert.equal(metric(ui.view(), "Ready 节点"), "0");
  ui.advance(1);
  assert.equal(metric(ui.view(), "Ready 节点"), "1");
  ui.advance(500);
  assert.equal(metric(ui.view(), "Ready 节点"), "0");
  assert.equal(ui.readCount(), 1);
});

test("restoring a tab rechecks expiry even if timers were throttled", async () => {
  const ui = await transitions();
  ui.advance(1001, false);
  ui.resume();
  assert.equal(metric(ui.view(), "Ready 节点"), "0");
  assert.equal(ui.readCount(), 1);
});

test("a failed read clears previous data, and only a fresh success restores it", async () => {
  const ui = await transitions();
  await ui.refresh("failure");
  assert.equal(ui.view().includes("fixture-node"), false);
  assert.equal(ui.timers(), 0);
  await ui.refresh("success");
  assert.equal(metric(ui.view(), "Ready 节点"), "1");
  ui.advance(1000);
  assert.equal(metric(ui.view(), "Ready 节点"), "0");
});

// Test the exact helper loaded with the existing embedded renderer.
test("explicit observation mode and live session fences never fall back", async () => {
  const { readSnapshot } = await preview([]);
  const session = { authenticated: true, project_id: "project-a", csrf_token: "session-a" };
  const live = { data_mode: "live", items: [{ source: "kubernetes/core/v1/node.status", project_id: "project-a" }] };
  const demo = { data_mode: "demo", items: [{ source: "synthetic/demo" }] };
  const cases = [
    ["demo only", "demo", [demo], true, 1],
    ["live scoped", "live", [session, live, session], true, 3],
    ["live rejects demo", "live", [session, demo], false, 2],
    ["demo rejects live", "demo", [live], false, 1],
    ["foreign project", "live", [session, { ...live, items: [{ ...live.items[0], project_id: "other" }] }], false, 2],
    ["synthetic live source", "live", [session, { ...live, items: demo.items }], false, 2],
    ["anonymous denied", "live", [null], false, 1],
    ["upstream failed", "live", [session, null], false, 2],
    ["logout mid-read", "live", [session, live, null], false, 3],
    ["project changed", "live", [session, live, { ...session, project_id: "other" }], false, 3],
    ["same project session replaced", "live", [session, live, { ...session, csrf_token: "session-b" }], false, 3],
    ["missing session fence", "live", [{ authenticated: true, project_id: "project-a" }], false, 1],
    ["invalid mode", "unknown", [], false, 0],
    ["null item", "demo", [{ data_mode: "demo", items: [null] }], false, 1],
  ];
  for (const [name, mode, replies, ok, count] of cases) {
    const paths = [];
    const fetcher = async (path, options) => {
      paths.push(path);
      assert.equal(options.cache, "no-store");
      assert.equal(options.credentials, "same-origin");
      assert.equal(options.redirect, "error");
      const reply = replies[paths.length - 1];
      return { ok: reply != null, json: async () => reply };
    };
    if (ok) {
      const payload = await readSnapshot(mode, fetcher);
      assert.equal(payload, replies[mode === "live" ? 1 : 0], name);
    } else {
      await assert.rejects(readSnapshot(mode, fetcher), undefined, name);
    }
    const expected = mode === "live"
      ? ["/api/v1/console/session", "/api/v1/observations", "/api/v1/console/session"]
      : ["/api/v1/observations"];
    assert.deepEqual(paths, expected.slice(0, count), name);
  }
});

test("live login and logout reuse same-origin endpoints and reject unverified responses", async () => {
  const { login, logout } = await preview([]);
  const calls = [];
  const fetcher = async (path, options) => {
    calls.push([path, options]);
    assert.equal(options.cache, "no-store");
    assert.equal(options.credentials, "same-origin");
    assert.equal(options.redirect, "error");
    return { ok: true, status: path.endsWith("/logout") ? 204 : 200,
      json: async () => ({ authenticated: true, csrf_token: "fixture-token" }) };
  };
  await login("fixture-admin", "fixture-password", fetcher);
  await logout(fetcher);
  assert.deepEqual(calls.map(([p]) => p), ["/api/v1/console/login", "/api/v1/console/session", "/api/v1/console/logout"]);
  assert.equal(calls[0][1].method, "POST");
  assert.deepEqual(JSON.parse(calls[0][1].body), { username: "fixture-admin", password: "fixture-password" });
  assert.equal(calls[2][1].headers["X-CCP-CSRF"], "fixture-token");
  await assert.rejects(login("a", "b", async () => ({ ok: false })));
  await assert.rejects(logout(async () => ({ ok: true, json: async () => ({ authenticated: true }) })));
});
