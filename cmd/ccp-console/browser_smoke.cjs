"use strict";

// Real browser + actual Go Console handler or verified extracted binaries.
// Live pins only its disposable Console TLS public key.
const assert = require("node:assert/strict");
const { spawn } = require("node:child_process");
const { once } = require("node:events");
const fs = require("node:fs/promises");
const os = require("node:os");
const path = require("node:path");
const { pathToFileURL } = require("node:url");
const [chrome, origin, pin, scenario] = process.argv.slice(2);
const demoMode = pin === "--demo";
const scopedReportMode = pin === "--scoped-nvidia-report";
const reportMode = pin === "--nvidia-report" || scopedReportMode;
const localMode = demoMode || reportMode;
const installedLiveMode = scenario === "--installed-live";
const realKindMode = scenario === "--real-kind-reader";
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));

async function until(predicate, label, timeout = 10000) {
  const end = Date.now() + timeout;
  while (Date.now() < end) {
    if (await predicate()) return;
    await sleep(50);
  }
  throw new Error("browser condition not met: " + label);
}

async function main() {
  assert.equal(typeof WebSocket, "function", "Node with native WebSocket required");
  assert.ok(scenario === undefined || ((installedLiveMode || realKindMode) && !localMode), "unknown browser smoke scenario");
  if (reportMode) {
    assert.ok(path.isAbsolute(origin) && path.extname(origin) === ".html" && (await fs.stat(origin)).isFile(), "local HTML report required");
  } else {
    assert.match(origin, demoMode ? /^http:\/\/127\.0\.0\.1:\d+$/ : /^https:\/\/127\.0\.0\.1:\d+$/);
  }
  if (!localMode) assert.match(pin, /^[A-Za-z0-9+/]{43}=$/, "disposable TLS public key pin required");
  const profile = await fs.mkdtemp(path.join(os.tmpdir(), "ccp-browser-"));
  const child = spawn(chrome, [
    "--headless=new", "--no-first-run", "--no-default-browser-check",
    "--disable-background-networking", "--disable-component-update", "--disable-dev-shm-usage",
    "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=0",
    "--user-data-dir=" + profile,
    ...(localMode ? [] : ["--ignore-certificate-errors-spki-list=" + pin]), "about:blank",
  ], { stdio: ["ignore", "ignore", "pipe"] });
  let ws, launchError, stderr = "";
  let ready = false;
  child.stderr.setEncoding("utf8");
  child.stderr.on("data", chunk => { stderr = (stderr + chunk).slice(-8192); });
  child.on("error", error => { launchError = error; });
  const closed = once(child, "close").catch(() => {});
  try {
    let tab;
    // Wait for both the port file and the actual page target; a port file
    // alone is not browser readiness. No test retries or sandbox bypass.
    await until(async () => {
      if (launchError) throw launchError;
      if (child.exitCode !== null || child.signalCode !== null) {
        throw new Error("browser exited at launch: code=" + child.exitCode + " signal=" + child.signalCode);
      }
      try {
        const port = Number((await fs.readFile(path.join(profile, "DevToolsActivePort"), "utf8")).split("\n")[0]);
        if (!Number.isInteger(port) || port < 1 || port > 65535) return false;
        const response = await fetch("http://127.0.0.1:" + port + "/json/list", {
          redirect: "error", signal: AbortSignal.timeout(1000),
        });
        if (!response.ok) return false;
        const targets = await response.json();
        tab = targets.find(target => target.type === "page");
        if (!tab?.webSocketDebuggerUrl) return false;
        const endpoint = new URL(tab.webSocketDebuggerUrl);
        return endpoint.protocol === "ws:" && endpoint.hostname === "127.0.0.1" &&
          Number(endpoint.port) === port && endpoint.pathname.startsWith("/devtools/page/");
      } catch { return false; }
    // kind shares runner CPU and memory with the control-plane container.
    // Give startup (not user-flow assertions) a bounded longer budget.
    }, "DevTools endpoint", realKindMode ? 60000 : 25000);
    ready = true;
    ws = new WebSocket(tab.webSocketDebuggerUrl);
    await Promise.race([once(ws, "open"), sleep(5000).then(() => { throw Error("DevTools connect timeout"); })]);
    let id = 0;
    const pending = new Map();
    const exceptions = [];
    ws.addEventListener("message", event => {
      const data = JSON.parse(event.data);
      if (data.method === "Runtime.exceptionThrown") exceptions.push(data.method);
      if (!pending.has(data.id)) return;
      const done = pending.get(data.id);
      pending.delete(data.id);
      if (data.error) done.reject(new Error("DevTools command failed"));
      else done.resolve(data.result);
    });
    const send = (method, params = {}) => new Promise((resolve, reject) => {
      const request = ++id;
      pending.set(request, { resolve, reject });
      ws.send(JSON.stringify({ id: request, method, params }));
    });
    async function evaluate(expression) {
      const result = await send("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true });
      if (result.exceptionDetails) throw new Error("browser evaluation failed");
      return result.result.value;
    }
    const byID = id => "document.getElementById(" + JSON.stringify(id) + ")";
    const connection = () => evaluate(byID("connection") + "?.textContent");
    const view = () => evaluate(byID("view") + "?.textContent");
    const evidence = selector => evaluate(
      'Array.from(document.querySelectorAll(' + JSON.stringify(selector) + '), row => Object.fromEntries(Array.from(row.querySelectorAll(".evidence-field"), field => [field.querySelector(".evidence-label").textContent, field.querySelector(".evidence-value").textContent])))'
    );
    const nodeLabels = ["节点", "集群", "状态", "诊断", "身份与来源", "观察窗口"];
    const associatedLabels = ["扩展资源名", "Capacity（上报）", "Allocatable（上报）", "观察新鲜度"];
    async function assertCompactTable(id, labels) {
      const layout = await evaluate(`(() => {
        const wrap = ${byID(id)};
        const row = wrap.querySelector("tbody tr");
        return {
          visibleLabels: [...row.querySelectorAll(".compact-label")]
            .filter(e => getComputedStyle(e).display !== "none").map(e => e.textContent),
          fits: wrap.scrollWidth <= wrap.clientWidth && document.documentElement.scrollWidth <= innerWidth,
          touch: [...wrap.querySelectorAll(".node-detail-link")].every(b => b.getBoundingClientRect().height >= 44),
          semantics: wrap.tabIndex === 0 && wrap.getAttribute("role") === "region" &&
            row.getAttribute("role") === "row" && [...row.cells].every(cell => cell.getAttribute("role") === "cell"),
        };
      })()`);
      assert.deepEqual(layout, { visibleLabels: labels, fits: true, touch: true, semantics: true }, id + " fits without horizontal scroll");
    }
    function assertProvenance(fields) {
      assert.equal(fields["resourceVersion"], "42");
      assert.equal(fields["来源版本"], "42");
      assert.equal(fields["来源"], "kubernetes/core/v1/node.status");
      assert.equal(fields["项目"], "project-a");
      const observed = Date.parse(fields["观察开始（原始时间）"]);
      const expires = Date.parse(fields["有效截止（原始时间）"]);
      assert.ok(Number.isFinite(observed) && expires > observed, "valid observation interval");
    }
    await send("Runtime.enable");
    await send("Page.enable");
    const navigation = await send("Page.navigate", { url: reportMode ? pathToFileURL(origin).href : origin + "/" });
    assert.equal(navigation.errorText, undefined, "navigation failed");
    if (reportMode) {
      await until(async () => await evaluate('document.readyState === "complete" && document.title === "CCP · NVIDIA 设备观察报告"'), "offline report ready");
      assert.deepEqual(await evaluate('Array.from(document.querySelectorAll("meter"), e => e.value)'), [0.01, 67, 23, 0]);
      assert.equal(await evaluate('document.querySelectorAll(".device").length'), 2);
      const first = "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb";
      const second = "GPU-aaaaaaaa-0000-1111-2222-cccccccccccc";
      const rows = await evaluate(`Array.from(document.querySelectorAll(".index-row"),row=>({
        uuid:row.querySelector("a").textContent,
        values:[...row.querySelectorAll(".index-value")].map(e=>e.textContent)
      }))`);
      assert.deepEqual(rows,[
        {uuid:first,values:["约 0.01%","67%","23%","42 °C","0"]},
        {uuid:second,values:["约 0.00%","未支持","未支持","0 °C","5"]}
      ]);
      assert.deepEqual(await evaluate(`[...document.querySelectorAll(".reading-card")].map(card=>({
        key:card.dataset.reading,value:card.querySelector(".reading-value").textContent,
        coverage:card.querySelector(".reading-coverage").textContent,
        target:card.querySelector("a")?.hash
      }))`), [
        {key:"framebuffer",value:"约 0.01%",coverage:"已测 2 条 · 未支持 0 条",target:"#device-"+first},
        {key:"gpu",value:"67%",coverage:"已测 1 条 · 未支持 1 条",target:"#device-"+first},
        {key:"memory-activity",value:"23%",coverage:"已测 1 条 · 未支持 1 条",target:"#device-"+first},
        {key:"temperature",value:"42 °C",coverage:"已测 2 条 · 未支持 0 条",target:"#device-"+first},
        {key:"ecc",value:"1 条",coverage:"已测 2 条 · 未支持 0 条",target:"#device-"+second}
      ], "summary preserves raw maxima, zero-vs-unsupported coverage and nonzero ECC records");
      for (const [uuid, readings] of [[first,["1048576 / 8589934592 bytes","17 / 8192 MiB","约 1.00 MiB / 8.00 GiB"]],
                                      [second,["0 / 8589934592 bytes","2 / 8192 MiB","约 0 B / 8.00 GiB","未支持"]]]) {
        const text = await evaluate(byID("device-"+uuid)+".innerText");
        for (const expected of readings) assert.ok(text.includes(expected), expected);
      }
      const text = await evaluate("document.body.innerText");
      for (const expected of ["私有报告", "未签名 · 非容量权威", "本机身份未证明", "不是健康证明", "物理 GPU 验收依据"]) {
        assert.ok(text.includes(expected), expected);
      }
      if (scopedReportMode) {
        assert.deepEqual(await evaluate('Array.from(document.querySelectorAll(".reference-summary .value"), e => e.textContent)'), ["3","3","2"]);
        assert.deepEqual(await evaluate('Array.from(document.querySelectorAll(".plugin-reference dd:last-child"), e => e.textContent)'), ["opaque<script>","opaque<script>","opaque<script>"]);
        const grouped = await evaluate(`[...document.querySelectorAll(".workload-pod")].map(card=>({
          id:card.id, pod:card.querySelector("h3").textContent,
          identity:[...card.querySelectorAll(".pod-identity dd")].map(e=>e.textContent),
          plugins:[...card.querySelectorAll(".plugin-reference strong")].map(e=>e.textContent),
          claims:[...card.querySelectorAll(".claim-reference dd")].map(e=>e.textContent)
        }))`);
        assert.deepEqual(grouped,[
          {id:"pod-reference-1",pod:"dra-worker",identity:["dra-uid","pod/8"],plugins:[],claims:["team-scoped / dra-claim"]},
          {id:"pod-reference-2",pod:"gpu-worker",identity:["pod-uid<&>","pod/7"],plugins:["gpu-worker / trainer","gpu-worker / sidecar"],claims:["team-scoped / test-claim"]},
          {id:"pod-reference-3",pod:"inference",identity:["inference-uid","pod/9"],plugins:["inference / server"],claims:[]}
        ]);
        assert.deepEqual(await evaluate(`[...document.querySelectorAll(".workload-index-row")].map(row=>({
          name:row.querySelector("a").textContent,
          target:row.querySelector("a").hash,
          counts:[...row.querySelectorAll(".index-value")].map(e=>e.textContent)
        }))`),[
          {name:"dra-worker",target:"#pod-reference-1",counts:["0","1"]},
          {name:"gpu-worker",target:"#pod-reference-2",counts:["2","1"]},
          {name:"inference",target:"#pod-reference-3",counts:["1","0"]}
        ]);
        for (const expected of ["worker-01","team-scoped","pod/7","gpu-worker / trainer","gpu-worker / sidecar","不映射到上方物理 UUID","不是 GPU 数量","不能推断设备未分配或已经释放","不能推断无 DRA 分配"]) {
          assert.ok(text.includes(expected), expected);
        }
      } else {
        assert.equal(await evaluate('document.querySelectorAll(".reference-summary,.reference").length'), 0, "local report has no workload scope");
      }
      assert.equal(await evaluate('document.querySelectorAll("script,iframe,form,link,img,[src]").length'), 0);
      assert.equal(await evaluate(`[...document.querySelectorAll("a")].length===${scopedReportMode ? 18 : 10} &&
        [...document.querySelectorAll("a")].every(a=>a.getAttribute("href").startsWith("#") &&
          document.getElementById(a.hash.slice(1)) && a.origin===location.origin && a.pathname===location.pathname)`),true);
      assert.ok((await evaluate('document.querySelector(\'meta[http-equiv="Content-Security-Policy"]\').content')).includes("default-src 'none'"));
      assert.equal(await evaluate('performance.getEntriesByType("resource").length'), 0);
      for (const width of [320, 390, 768, 1440]) {
        await send("Emulation.setDeviceMetricsOverride", { width, height: 800, deviceScaleFactor: 1, mobile: false });
        await until(async () => await evaluate(`innerWidth === ${width}`), "report viewport " + width);
        assert.equal(await evaluate(`document.documentElement.scrollWidth <= innerWidth &&
          [...document.querySelectorAll(".device,.metric,.notice,.index-row,.index-sample,.jump,.reference,.workload-index-row,.workload-pod")].every(e => e.getBoundingClientRect().left >= 0 && e.getBoundingClientRect().right <= innerWidth) &&
          [...document.querySelectorAll(".jump")].every(e=>e.getBoundingClientRect().height>=44)`), true, "report fits " + width);
      }
      await send("Emulation.setDeviceMetricsOverride",{width:320,height:667,deviceScaleFactor:1,mobile:false});
      await until(()=>evaluate("innerWidth===320 && innerHeight===667"),"first mobile viewport");
      assert.equal(await evaluate(`(() => {
        window.scrollTo(0,0);
        const box=document.getElementById("device-index-action").getBoundingClientRect();
        return box.top>=0 && box.bottom<=innerHeight && box.height>=44;
      })()`),true,"first-screen device index entry");
      if (scopedReportMode) {
        assert.equal(await evaluate(`(() => {
          const box=document.getElementById("workload-index-action").getBoundingClientRect();
          return box.top>=0 && box.bottom<=innerHeight && box.height>=44;
        })()`),true,"first-screen scoped workload entry");
      }
      async function activate(selector,target) {
        await evaluate(`document.querySelector(${JSON.stringify(selector)}).focus()`);
        await send("Input.dispatchKeyEvent",{type:"keyDown",key:"Enter",code:"Enter",windowsVirtualKeyCode:13});
        await send("Input.dispatchKeyEvent",{type:"keyUp",key:"Enter",code:"Enter",windowsVirtualKeyCode:13});
        await until(async()=>await evaluate("location.hash === "+JSON.stringify("#"+target)), "fragment target "+target);
        assert.equal(await evaluate("document.activeElement.id"),target,"native fragment keyboard focus");
      }
      await activate("#device-index-action","gpu-index");
      await activate('.index-row a[href="#device-'+second+'"]',"device-"+second);
      await activate('#device-'+second+' a',"gpu-index");
      await activate('[data-reading="gpu"] a',"device-"+first);
      await activate('[data-reading="ecc"] a',"device-"+second);
      if (scopedReportMode) {
        await activate("#workload-index-action","workload-references");
        assert.equal(await evaluate(`(() => {
          const box=document.getElementById("workload-return-device").getBoundingClientRect();
          return box.top>=0 && box.bottom<=innerHeight && box.height>=44;
        })()`),true,"device return is visible on the first workload viewport");
        await activate('.workload-index-row a[href="#pod-reference-2"]',"pod-reference-2");
        await activate('#pod-reference-2 a[href="#workload-references"]',"workload-references");
        await activate('.workload-index-row a[href="#pod-reference-1"]',"pod-reference-1");
        await activate('#pod-reference-1 a[href="#workload-references"]',"workload-references");
        await activate("#workload-return-device","gpu-index");
      }
      assert.equal(await evaluate('performance.getEntriesByType("resource").length'), 0);
      assert.equal(exceptions.length, 0);
      if (scopedReportMode) {
        console.log("scoped_nvidia_html_browser=PASS fixture=synthetic references=separate offline=verified responsive=320,390,768,1440 physical_gpu=false");
        console.log("scoped_nvidia_html_pod_index=PASS grouping=verified mixed_owners=verified opaque_ids=preserved first_screen=320x667 return_visible=verified keyboard=verified zero_refs=not_free physical_gpu=false");
      } else {
        console.log("installed_nvidia_html_browser=PASS offline=verified responsive=320,390,768,1440 physical_gpu=false");
        console.log("installed_nvidia_html_index=PASS mixed_devices=verified uuid_join=verified keyboard=verified first_screen=320x667 fragments=local_only zero_vs_unsupported=verified physical_gpu=false");
      }
      return;
    }
    if (demoMode) {
      // Follow the packaged Demo quickstart, using the actual served HTML,
      // assets and synthetic observations. No source checkout is needed by
      // the running service, and no Live credential is involved.
      await until(async () => (await connection()) === "本地模拟数据已就绪", "installed Demo ready");
      assert.equal(await evaluate(byID("source") + ".textContent"), "synthetic/demo");
      assert.equal(await evaluate("document.body.dataset.mode === 'live'"), false);
      assert.equal(await evaluate('document.querySelector(".demo-banner").innerText.includes("模拟数据 · 非真实 GPU 监控")'), true);
      const metrics = () => evaluate('Array.from(document.querySelectorAll("#view .metric-value"), e => e.textContent)');
      assert.deepEqual(await metrics(), ["1", "3", "按资源名查看"]);
      assert.equal(await evaluate(byID("dashboard-task-title") + ".textContent"), "1 个节点需要关注");
      const attentionState = await evaluate(`(() => [...document.querySelectorAll(".attention-state")].map(b => ({id: b.id, count: b.querySelector(".attention-count").textContent, disabled: b.disabled})))()`);
      assert.deepEqual(attentionState, [
        {id:"node-attention-UNAVAILABLE", count:"0", disabled:true},
        {id:"node-attention-DEGRADED", count:"1", disabled:false},
        {id:"node-attention-UNKNOWN", count:"0", disabled:true},
        {id:"node-attention-STALE", count:"0", disabled:true},
      ]);
      await send("Emulation.setDeviceMetricsOverride", { width: 320, height: 667, deviceScaleFactor: 1, mobile: false });
      await until(() => evaluate("innerWidth === 320 && innerHeight === 667"), "short mobile dashboard viewport");
      assert.equal(await evaluate(`(() => {
        return ["node-attention-action", "dashboard-gpu-nodes-action"].every(id => {
          const b = document.getElementById(id).getBoundingClientRect();
          return b.top >= 0 && b.bottom <= document.documentElement.clientHeight && b.height >= 44;
        }) && document.documentElement.scrollWidth <= document.documentElement.clientWidth;
      })()`), true, "both primary Demo tasks are fully visible without horizontal overflow on the 320×667 viewport");
      for (const width of [320, 390, 768, 1024, 1440]) {
        await send("Emulation.setDeviceMetricsOverride", { width, height: 900, deviceScaleFactor: 1, mobile: false });
        await until(() => evaluate("innerWidth === " + width), "dashboard viewport " + width);
        assert.equal(await evaluate(`(() => {
          const panel = document.querySelector(".attention-summary");
          const box = panel.getBoundingClientRect();
          return panel === document.getElementById("view").firstElementChild &&
            box.left >= 0 && box.right <= innerWidth && panel.scrollWidth <= panel.clientWidth &&
            [...panel.querySelectorAll("button")].every(button => {
              const b = button.getBoundingClientRect();
              return b.height >= 44 && b.left >= box.left && b.right <= box.right;
            });
        })()`), true, "dashboard task actions fit at " + width + "px");
      }
      const taskEnter = { key: "Enter", code: "Enter", windowsVirtualKeyCode: 13, nativeVirtualKeyCode: 13 };
      await evaluate(byID("node-attention-DEGRADED") + ".focus();renderTimed(true)");
      assert.equal(await evaluate("document.activeElement.id"), "node-attention-DEGRADED");
      await send("Input.dispatchKeyEvent", { ...taskEnter, type: "keyDown", text: "\r", unmodifiedText: "\r" });
      await send("Input.dispatchKeyEvent", { ...taskEnter, type: "keyUp" });
      assert.equal(await evaluate(byID("record-status") + ".value"), "DEGRADED");
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 1 / 3 · 显示 1–1");
      assert.equal(await evaluate("document.activeElement.id"), "record-status");
      await evaluate('document.querySelector(\'[data-page="dashboard"]\').click()');
      console.log("installed_demo_attention_breakdown=PASS status_filter=verified focus=verified responsive=320,390,768,1024,1440 zero_disabled=verified");
      assert.equal(await evaluate(byID("dashboard-gpu-nodes-action") + ".textContent"), "查看 GPU 上报节点（2）");
      await send("Emulation.setDeviceMetricsOverride", { width: 320, height: 667, deviceScaleFactor: 1, mobile: false });
      await until(() => evaluate("innerWidth === 320"), "GPU node task on narrow viewport");
      await evaluate(byID("dashboard-gpu-nodes-action") + ".focus();renderTimed(true)");
      assert.equal(await evaluate("document.activeElement.id"), "dashboard-gpu-nodes-action");
      await send("Input.dispatchKeyEvent", { ...taskEnter, type: "keyDown", text: "\r", unmodifiedText: "\r" });
      await send("Input.dispatchKeyEvent", { ...taskEnter, type: "keyUp" });
      assert.equal(await evaluate("document.activeElement.id"), "record-node-gpu");
      assert.equal(await evaluate(byID("record-node-gpu") + ".value"), "CURRENT");
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 2 / 3 · 显示 1–2");
      assert.deepEqual(await evaluate('Array.from(document.querySelectorAll("#record-table-集群节点 .node-detail-link"), b => b.textContent)'), ["demo-gpu-nvidia-01", "demo-gpu-ascend-01"]);
      assert.equal(await evaluate(byID("record-node-gpu") + ".getBoundingClientRect().right <= document.documentElement.clientWidth && " + byID("record-node-gpu") + ".getBoundingClientRect().height >= 44 && document.documentElement.scrollWidth <= document.documentElement.clientWidth"), true);
      await evaluate(byID("record-status") + '.value="ATTENTION";' + byID("record-status") + '.dispatchEvent(new Event("change",{bubbles:true}))');
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 1 / 3 · 显示 1–1");
      await evaluate('document.querySelector("#record-table-集群节点 .node-detail-link").click()');
      assert.equal((await evidence("#view .node-detail"))[0]["Node UID"], "synthetic-node-ascend");
      await evaluate('document.querySelector(".associated-reports .node-detail-link").click()');
      assert.equal((await evidence("#view .gpu-detail"))[0]["物理设备状态"], "未验证");
      await evaluate(byID("gpu-detail-close") + ".click()");
      assert.equal(await evaluate(byID("record-node-gpu") + ".value"), "CURRENT");
      assert.equal(await evaluate("document.activeElement.closest('.associated-reports') !== null"), true);
      await evaluate(byID("record-reset") + ".click()");
      assert.equal(await evaluate(byID("record-node-gpu") + ".value"), "ALL");
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 3 / 3 · 显示 1–3");
      await evaluate(`document.querySelector('[data-page="dashboard"]').click()`);
      console.log("installed_demo_gpu_node_task=PASS unique_owners=2 attention=verified node_gpu_return=verified keyboard=verified first_screen=320x667 physical_gpu=false");
      await evaluate(byID("dashboard-gpu-action") + ".focus()");
      await send("Input.dispatchKeyEvent", { ...taskEnter, type: "keyDown", text: "\r", unmodifiedText: "\r" });
      await send("Input.dispatchKeyEvent", { ...taskEnter, type: "keyUp" });
      assert.equal(await evaluate(byID("page-title") + ".textContent"), "GPU 资源上报");
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 2 / 2 · 显示 1–2");
      assert.equal(await evaluate("document.activeElement.id"), "record-resource");
      assert.equal(await evaluate(byID("record-status-label") + ".textContent"), "观察新鲜度");
      assert.deepEqual(await evaluate(`Array.from(${byID("record-status")}.options, o => o.value)`), ["ALL", "CURRENT", "UNKNOWN", "STALE"]);
      const selectFreshness = value => evaluate(byID("record-status") + ".value=" + JSON.stringify(value) + ";" + byID("record-status") + '.dispatchEvent(new Event("change", {bubbles:true}))');
      await selectFreshness("CURRENT");
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 2 / 2 · 显示 1–2");
      assert.deepEqual(await evaluate('Array.from(document.querySelectorAll("#view .panel:last-of-type tbody .pill"), e => e.textContent)'), ["观察有效", "观察有效"]);
      assert.ok((await evidence("#view .panel:last-of-type tbody tr")).every(fields => fields["物理设备状态"] === "未验证"));
      for (const value of ["UNKNOWN", "STALE"]) {
        await selectFreshness(value);
        assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 0 / 2");
      }
      await selectFreshness("ALL");
      console.log("installed_demo_gpu_freshness=PASS current_filter=verified unknown_expired_filter=verified physical_status=unverified");
      // Compare current declared counts without converting them into utilization.
      assert.equal(await evaluate(byID("gpu-comparison-counts") + ".textContent"), "差异 1 · 相等 1 · 不可比较 0");
      await send("Emulation.setDeviceMetricsOverride", { width: 320, height: 667, deviceScaleFactor: 1, mobile: false });
      await until(() => evaluate("innerWidth === 320"), "GPU comparison narrow viewport");
      assert.equal(await evaluate(`(() => {
        const panel = document.querySelector(".gpu-comparison-summary");
        const b = ${byID("gpu-comparison-LOWER")}.getBoundingClientRect();
        return b.height >= 44 && b.left >= 0 && b.right <= innerWidth &&
          panel.scrollWidth <= panel.clientWidth && document.documentElement.scrollWidth <= innerWidth;
      })()`), true, "GPU comparison action fits on a narrow phone");
      await evaluate(byID("gpu-comparison-LOWER") + ".focus()");
      await send("Input.dispatchKeyEvent", { ...taskEnter, type: "keyDown", text: "\r", unmodifiedText: "\r" });
      await send("Input.dispatchKeyEvent", { ...taskEnter, type: "keyUp" });
      assert.equal(await evaluate(byID("record-comparison") + ".value"), "LOWER");
      assert.equal(await evaluate("document.activeElement.id"), "record-comparison");
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 1 / 2 · 显示 1–1");
      await evaluate('document.querySelector("#view .panel:last-of-type .node-detail-link").click()');
      const difference = (await evidence("#view .gpu-detail"))[0];
      assert.equal(difference["扩展资源名"], "huawei.com/Ascend910");
      assert.equal(difference["上报数量核对"], "Allocatable 比 Capacity 少 2（上报单位）");
      await evaluate(byID("record-reset") + ".click()");
      assert.equal(await evaluate(byID("record-comparison") + ".value"), "ALL");
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 2 / 2 · 显示 1–2");
      await send("Emulation.setDeviceMetricsOverride", { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false });
      await until(() => evaluate("innerWidth === 1440"), "restore desktop viewport");
      console.log("installed_demo_gpu_comparison=PASS counts=verified drilldown=verified keyboard=verified mobile=320 physical_gpu=false");
      await evaluate('document.querySelector(\'[data-page="dashboard"]\').click()');
      console.log("installed_demo_dashboard_tasks=PASS attention=verified gpu_entry=verified focus=verified responsive=320,390,768,1024,1440 physical_gpu=false");
      const groupAction = byID("gpu-group-" + encodeURIComponent("huawei.com/Ascend910"));
      await evaluate(groupAction + ".focus();" + groupAction + ".click()");
      assert.equal(await evaluate(byID("page-title") + ".textContent"), "GPU 资源上报");
      assert.equal(await evaluate(byID("record-resource") + ".value"), "huawei.com/Ascend910");
      assert.equal(await evaluate("document.activeElement.id"), "record-resource");
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 1 / 2 · 显示 1–1");
      await evaluate(byID("record-reset") + ".click()");
      await evaluate('document.querySelector(\'[data-page="dashboard"]\').click()');
      assert.equal(await evaluate(`(() => {
        const action = document.querySelector(".attention-action");
        action.focus();
        renderTimed(true);
        const replacement = document.querySelector(".attention-action");
        return replacement !== action && document.activeElement === replacement;
      })()`), true, "passive repaint retains attention action focus");
      assert.equal(await evaluate(`(async () => {
        const old = document.querySelector(".attention-action");
        await refresh();
        old.click();
        return ${byID("page-title")}.textContent === "资源总览";
      })()`), true, "old attention action cannot navigate a replaced snapshot");
      await send("Emulation.setDeviceMetricsOverride", { width: 390, height: 844, deviceScaleFactor: 1, mobile: false });
      await until(() => evaluate("innerWidth === 390"), "installed Demo narrow node viewport");
      await assertCompactTable("record-table-节点状态", nodeLabels);
      await evaluate('document.querySelector(".attention-action").click()');
      assert.equal(await evaluate(byID("record-status") + ".value"), "ATTENTION");
      await assertCompactTable("record-table-集群节点", nodeLabels);
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 1 / 3 · 显示 1–1");
      await evaluate('document.querySelector("#view .node-detail-link").click()');
      const nodeDetail = (await evidence("#view .node-detail"))[0];
      assert.equal(nodeDetail["Node UID"], "synthetic-node-ascend");
      assert.equal(nodeDetail["源诊断码"], "NODE_UNSCHEDULABLE");
      assert.equal(nodeDetail["来源"], "synthetic/demo");
      await assertCompactTable("record-table-关联-GPU-资源上报", associatedLabels);
      assert.equal(await evaluate(byID("node-detail-close") + ".getBoundingClientRect().height >= 44"), true);
      await evaluate('document.querySelector(".associated-reports .node-detail-link").click()');
      assert.equal(await evaluate(byID("page-title") + ".textContent"), "GPU 资源上报");
      const gpuDetail = (await evidence("#view .gpu-detail"))[0];
      assert.equal(gpuDetail["扩展资源名"], "huawei.com/Ascend910");
      assert.equal(gpuDetail["所属 Node UID（非设备 UID）"], "synthetic-node-ascend");
      assert.equal(gpuDetail["Capacity（上报）"], "8");
      assert.equal(gpuDetail["Allocatable（上报）"], "6");
      assert.equal(gpuDetail["来源"], "synthetic/demo");
      assert.equal(await evaluate(byID("gpu-detail-close") + ".textContent"), "返回节点详情");
      await evaluate(byID("gpu-detail-close") + ".click()");
      assert.equal((await evidence("#view .node-detail"))[0]["Node UID"], "synthetic-node-ascend");
      assert.equal(await evaluate(byID("record-status") + ".value"), "ATTENTION");
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 1 / 3 · 显示 1–1");
      assert.equal(await evaluate('document.activeElement === document.querySelector(".associated-reports .node-detail-link")'), true);
      await evaluate('document.activeElement.click()');
      await evaluate("refresh()");
      assert.equal(await evaluate(byID("gpu-detail-close") + ".textContent"), "关闭 GPU 详情", "new observations do not inherit the old return route");
      await evaluate(byID("gpu-detail-close") + ".click()");
      assert.equal(await evaluate(byID("page-title") + ".textContent"), "GPU 资源上报");
      assert.equal(await evaluate('document.querySelector(".gpu-detail") === null'), true);
      console.log("installed_demo_gpu_return=PASS node_filter=retained focus=restored old_snapshot=discarded");
      await evaluate('document.querySelector(\'[data-page="gpus"]\').click()');
      const fullMetrics = await metrics();
      assert.deepEqual(fullMetrics, ["2", "按资源名查看", "按资源名查看"]);
      await evaluate(byID("record-query") + '.value="no-such-node";' +
        byID("record-query") + '.dispatchEvent(new Event("input", {bubbles:true}))');
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 0 / 2");
      await evaluate(groupAction + ".click()");
      assert.equal(await evaluate(byID("record-resource") + ".value"), "huawei.com/Ascend910");
      assert.equal(await evaluate(byID("record-query") + ".value"), "");
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 1 / 2 · 显示 1–1");
      assert.deepEqual(await metrics(), fullMetrics);
      assert.equal(await evaluate(byID("record-bottom-next") + " === null"), true, "single-page reports need no second pager");
      assert.equal(await evaluate('document.querySelector("#view .panel:last-of-type .node-detail-link").textContent'), "huawei.com/Ascend910");
      await send("Emulation.setDeviceMetricsOverride", { width: 390, height: 844, deviceScaleFactor: 1, mobile: false });
      await until(() => evaluate("innerWidth === 390"), "installed Demo narrow viewport");
      assert.equal(await evaluate('document.documentElement.scrollWidth <= innerWidth && Array.from(document.querySelectorAll("#view .table-wrap")).every(table => table.scrollWidth <= table.clientWidth)'), true);
      assert.equal(await evaluate(groupAction + ".getBoundingClientRect().height >= 44"), true);
      await evaluate(groupAction + ".focus();renderTimed(true)");
      assert.equal(await evaluate("document.activeElement.id"), "gpu-group-" + encodeURIComponent("huawei.com/Ascend910"));
      await evaluate(byID("refresh") + ".click()");
      await until(async () => (await connection()) === "本地模拟数据已就绪", "installed Demo refresh");
      assert.equal(await evaluate(byID("record-resource") + ".value"), "huawei.com/Ascend910");
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 1 / 2 · 显示 1–1");
      await evaluate(byID("record-reset") + ".click()");
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 2 / 2 · 显示 1–2");
      await evaluate(byID("record-query") + '.value="no-such-resource";' +
        byID("record-query") + '.dispatchEvent(new Event("input", {bubbles:true}))');
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 0 / 2");
      assert.equal(await evaluate(byID("record-empty-reset") + ".getBoundingClientRect().height >= 44"), true);
      await evaluate(byID("record-empty-reset") + ".click()");
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 2 / 2 · 显示 1–2");
      assert.equal(await evaluate("document.activeElement.id"), "record-table-GPU-资源记录");
      console.log("installed_demo_empty_reset=PASS local_filter=verified focus=verified mobile=verified");
      assert.equal(await evaluate('document.querySelector(".demo-banner").innerText.includes("模拟数据 · 非真实 GPU 监控")'), true);
      assert.equal(await evaluate("localStorage.length + sessionStorage.length"), 0);
      assert.equal(await evaluate("location.href"), origin + "/");
      assert.deepEqual(exceptions, [], "uncaught browser exceptions");
      console.log("installed_demo_node_mobile=PASS dashboard=verified clusters=verified associated_gpu=verified touch=verified");
      console.log("installed_demo_group_drilldown=PASS exact_filter=verified focus=verified totals=unchanged mobile=verified");
      console.log("installed_demo_chromium=PASS data_mode=demo diagnostic_journey=verified mobile=verified physical_gpu=false");
      return;
    }
    if (realKindMode) {
      // Real kind and Helm-issued tokens; no upstream HTTP fixture.
      const work = process.env.CCP_KIND_BROWSER_WORK;
      const nodeName = process.env.CCP_KIND_EXPECTED_NODE;
      const nodeUID = process.env.CCP_KIND_EXPECTED_UID;
      assert.ok(path.isAbsolute(work) && nodeName && nodeUID);
      const tokenPath = path.join(work, "browser.token");
      async function replaceToken(name) {
        const next = tokenPath + ".next";
        await fs.copyFile(path.join(work, name), next, require("node:fs").constants.COPYFILE_EXCL);
        await fs.chmod(next, 0o600);
        await fs.rename(next, tokenPath);
      }
      const apiStatus = route => evaluate("fetch(" + JSON.stringify(route) + ', {cache:"no-store"}).then(r=>r.status)');
      await until(async () => (await connection())?.includes("未登录或会话已过期，请登录"), "real kind anonymous");
      assert.equal(await apiStatus("/api/v1/observations"), 401);
      assert.ok(!(await view()).includes(nodeName));
      await evaluate(byID("username") + '.value="admin";' +
        byID("password") + '.value="ccp-consumer-test-only";' + byID("login") + ".click()");
      await until(async () => (await connection()) === "Live 数据已验证", "real kind sign-in");
      assert.equal(await evaluate(byID("password") + ".value"), "");
      async function assertRealNode() {
        const data = await evaluate('fetch("/api/v1/observations", {cache:"no-store"}).then(async r=>({status:r.status,body:await r.json()}))');
        assert.equal(data.status, 200);
        assert.equal(data.body.data_mode, "live");
        const item = data.body.items.find(x => x.resource.kind === "Node" && x.resource.name === nodeName);
        assert.ok(item, "expected real Node");
        assert.equal(item.resource.uid, nodeUID);
        assert.equal(item.project_id, "project-ci");
        assert.equal(item.source, "kubernetes/core/v1/node.status");
        assert.ok(item.resource.resource_version);
        assert.ok(data.body.items.every(x => x.resource.kind === "Node"), "kind has no GPU resource reports");
      }
      await evaluate('document.querySelector(\'[data-page="clusters"]\').click()');
      await until(async () => (await view()).includes(nodeName), "real Node visible in browser");
      await assertRealNode();
      await replaceToken("denied.token");
      await evaluate(byID("refresh") + ".click()");
      await until(async () => (await connection())?.includes("Live 数据读取或验证失败，请刷新重试"), "real RBAC denial");
      assert.ok(!(await view()).includes(nodeName), "denied read must clear stale inventory");
      assert.equal(await apiStatus("/api/v1/observations"), 502);
      assert.equal(await apiStatus("/api/v1/console/session"), 200);
      await replaceToken("ccp-reader-b.token");
      await evaluate(byID("refresh") + ".click()");
      await until(async () => (await connection()) === "Live 数据已验证", "real token replacement recovery");
      await assertRealNode();
      await evaluate(byID("logout") + ".click()");
      await until(async () => (await connection()) === "已退出登录", "real kind logout");
      assert.equal(await apiStatus("/api/v1/console/session"), 401);
      assert.equal(await apiStatus("/api/v1/observations"), 401);
      assert.ok(!(await view()).includes(nodeName));
      assert.equal(await evaluate("localStorage.length + sessionStorage.length"), 0);
      assert.deepEqual(exceptions, [], "uncaught browser exceptions");
      console.log("console_reader_browser=PASS upstream=real_kind tls=leaf_pin login=verified rbac_denial=verified hot_token_replacement=verified logout=verified physical_gpu=false");
      return;
    }
    if (installedLiveMode) {
      // The upstream fixture atomically replaces its projected token after
      // each of the first two reads: valid A, denied, valid B. Only the
      // installed Console reads that file; the browser uses its normal UI.
      await until(async () => (await connection())?.includes("未登录或会话已过期，请登录"), "installed Live sign-in guidance");
      assert.equal(await evaluate("document.body.dataset.mode"), "live");
      assert.ok(!(await view()).includes("consumer-fixture-node"));
      const connectionChecks = () => evaluate(`[${byID("session-check")}.textContent, ${byID("node-source-check")}.textContent]`);
      assert.deepEqual(await connectionChecks(), ["需登录", "未确认"]);
      assert.equal(await evaluate(byID("live-recovery-title") + ".textContent"), "登录后查看资源");
      assert.equal(await evaluate(byID("dashboard-task-title") + " === null"), true, "anonymous Live has no task counts");
      await send("Emulation.setDeviceMetricsOverride", { width: 390, height: 844, deviceScaleFactor: 1, mobile: false });
      await until(() => evaluate("innerWidth === 390"), "installed Live narrow recovery viewport");
      assert.equal(await evaluate(`(() => {
        const button = ${byID("live-recovery-action")};
        const box = button.getBoundingClientRect();
        return button.textContent === "前往登录" && box.height >= 44 &&
          box.left >= 0 && box.right <= innerWidth && document.documentElement.scrollWidth <= innerWidth;
      })()`), true, "recovery action fits at phone width");
      await evaluate(byID("live-recovery-action") + ".click()");
      assert.equal(await evaluate("document.activeElement.id"), "username");
      await evaluate(byID("username") + '.value="admin";' +
        byID("password") + '.value="ccp-consumer-test-only";' + byID("login") + ".click()");
      await until(async () => (await connection()) === "Live 数据已验证", "installed Live first observation");
      assert.deepEqual(await connectionChecks(), ["已校验", "读取成功"]);
      assert.equal(await evaluate(byID("password") + ".value"), "");
      assert.equal(await evaluate(byID("live-recovery-action") + " === null"), true);
      assert.ok((await view()).includes("nvidia.com/gpu"), "Dashboard shows single resource name");
      assert.equal(await evaluate(byID("dashboard-task-title") + ".textContent"), "1 个节点 Ready 观察正常");
      assert.equal(await evaluate('document.querySelector(".dashboard-task-breakdown") === null'), true, "all Ready shows no empty status categories");
      assert.equal(await evaluate(byID("node-attention-action") + ".textContent"), "查看全部节点");
      await evaluate(byID("node-attention-action") + ".click()");
      assert.equal(await evaluate(byID("record-status") + ".value"), "ALL");
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 1 / 1 · 显示 1–1");
      assert.equal(await evaluate("document.activeElement.id"), "record-status");
      await evaluate('document.querySelector(\'[data-page="dashboard"]\').click()');
      console.log("installed_live_dashboard_tasks=PASS signed_out=hidden ready=verified full_list=verified focus=verified physical_gpu=false");
      await evaluate(byID("gpu-group-" + encodeURIComponent("nvidia.com/gpu")) + ".click()");
      assert.equal(await evaluate(byID("page-title") + ".textContent"), "GPU 资源上报");
      assert.equal(await evaluate(byID("record-resource") + ".value"), "nvidia.com/gpu");
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 1 / 1 · 显示 1–1");
      async function openReport(version, allocatable) {
        await evaluate('document.querySelector("#view .node-detail-link").click()');
        const fields = (await evidence("#view .gpu-detail"))[0];
        assert.equal(fields["扩展资源名"], "nvidia.com/gpu");
        assert.equal(fields["所属 Node UID（非设备 UID）"], "fixture-uid");
        assert.equal(fields["集群"], "cluster-fixture");
        assert.equal(fields["项目"], "project-fixture");
        assert.equal(fields["来源"], "kubernetes/core/v1/node.status");
        assert.equal(fields["resourceVersion"], version);
        assert.equal(fields["来源版本"], version);
        assert.equal(fields["Capacity（上报）"], "2");
        assert.equal(fields["Allocatable（上报）"], allocatable);
      }
      assert.equal(await evaluate(byID("gpu-comparison-counts") + ".textContent"), "差异 0 · 相等 1 · 不可比较 0");
      assert.equal(await evaluate(byID("gpu-comparison-LOWER") + " === null"), true);
      await evaluate(byID("record-comparison") + '.value="EQUAL";' + byID("record-comparison") + '.dispatchEvent(new Event("change", {bubbles:true}))');
      await openReport("42", "2");
      await evaluate(byID("refresh") + ".click()");
      await until(async () => (await connection())?.includes("Live 数据读取或验证失败，请刷新重试"), "installed Live upstream denial");
      assert.equal(await evaluate(byID("connection") + '.classList.contains("error")'), true);
      const failedView = await view();
      for (const old of ["GPU 资源上报详情", "fixture-uid", "consumer-fixture-node", "nvidia.com/gpu"]) {
        assert.ok(!failedView.includes(old), "failed read retained " + old);
      }
      assert.ok(failedView.includes("没有模拟数据回退"));
      assert.ok(failedView.includes("Node 读取权限"));
      assert.equal(await evaluate(byID("live-recovery-title") + ".textContent"), "Kubernetes 读取权限不足");
      assert.deepEqual(await connectionChecks(), ["已校验", "读取失败"]);
      assert.ok(failedView.includes("SOURCE_PERMISSION") && failedView.includes("-check-node-source"));
      assert.equal(await evaluate(`(() => {
        const guide = document.querySelector(".preflight-guide");
        const box = guide.getBoundingClientRect();
        return box.left >= 0 && box.right <= innerWidth &&
          document.documentElement.scrollWidth <= innerWidth &&
          guide.scrollWidth <= guide.clientWidth;
      })()`), true, "preflight guidance fits at phone width");
      assert.ok(!failedView.includes("PRIVATE_UPSTREAM_MARKER") && !failedView.includes("fixture-token-denied"));
      assert.equal(await evaluate(byID("record-resource") + ".value"), "");
      assert.equal(await evaluate(byID("record-filter") + ".hidden"), true);
      assert.equal(await evaluate(byID("record-comparison") + ".value"), "ALL");
      assert.equal(await evaluate(byID("gpu-comparison-counts") + " === null"), true);
      assert.equal(await evaluate(byID("record-comparison-field") + ".hidden"), true);
      assert.equal(await evaluate(byID("live-recovery-action") + ".textContent"), "重新读取");
      await evaluate(byID("live-recovery-action") + ".focus();" + byID("live-recovery-action") + ".click()");
      await until(async () => (await connection()) === "Live 数据已验证", "installed Live rotated credential recovery");
      assert.deepEqual(await connectionChecks(), ["已校验", "读取成功"]);
      assert.equal(await evaluate('document.querySelector(".preflight-guide") === null'), true);
      assert.equal(await evaluate(byID("live-recovery-action") + " === null"), true);
      assert.equal(await evaluate("document.activeElement.id"), "refresh", "keyboard focus returns to the available refresh control");
      assert.equal(await evaluate('document.querySelector(".gpu-detail") === null'), true);
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 1 / 1 · 显示 1–1");
      assert.equal(await evaluate(byID("gpu-comparison-counts") + ".textContent"), "差异 1 · 相等 0 · 不可比较 0");
      await evaluate(byID("gpu-comparison-LOWER") + ".click()");
      assert.equal(await evaluate(byID("record-comparison") + ".value"), "LOWER");
      assert.equal(await evaluate("document.activeElement.id"), "record-comparison");
      await openReport("43", "0");
      const zeroDetail = (await evidence("#view .gpu-detail"))[0];
      assert.equal(zeroDetail["上报数量核对"], "Allocatable 比 Capacity 少 2（上报单位）");
      assert.equal(zeroDetail["物理设备状态"], "未验证");
      assert.equal(zeroDetail["源诊断码"], "NODE_ALLOCATABLE_NOT_FREE_CAPACITY");
      assert.equal(await evaluate('document.querySelector(".gpu-detail .reported-zero-note")?.innerText'), "明确上报零值");
      console.log("installed_live_reported_zero=PASS detail=verified not_free_capacity=verified");
      assert.equal(await evaluate(`(() => {
        const action = ${byID("gpu-detail-reference-action")};
        action.focus();
        renderTimed(true);
        const current = ${byID("gpu-detail-reference-action")};
        action.click();
        return !action.isConnected && document.activeElement === current &&
          current.getBoundingClientRect().height >= 44 && !liveBusy && liveGPUReferences === null;
      })()`), true, "report diagnostics rejects detached shortcut and preserves keyboard focus");
      const diagEnter = {key:"Enter", code:"Enter", windowsVirtualKeyCode:13, nativeVirtualKeyCode:13};
      await send("Input.dispatchKeyEvent", {...diagEnter, type:"keyDown", text:"\r", unmodifiedText:"\r"});
      await send("Input.dispatchKeyEvent", {...diagEnter, type:"keyUp"});
      assert.equal(await evaluate("document.activeElement.id"), "gpu-reference-action");
      assert.equal(await evaluate(byID("record-comparison") + ".value"), "LOWER");
      assert.equal(await evaluate("!liveBusy && liveGPUReferences === null"), true);
      await send("Emulation.setDeviceMetricsOverride", { width: 320, height: 667, deviceScaleFactor: 1, mobile: false });
      await until(() => evaluate("innerWidth === 320"), "independent diagnostics narrow viewport");
      assert.equal(await evaluate(byID("gpu-offline-guide") + ".open"), false, "offline guide is collapsed for ordinary resource browsing");
      await evaluate(byID("gpu-offline-guide-toggle") + ".focus()");
      await send("Input.dispatchKeyEvent", {...diagEnter, type:"keyDown", text:"\r", unmodifiedText:"\r"});
      await send("Input.dispatchKeyEvent", {...diagEnter, type:"keyUp"});
      await until(() => evaluate(byID("gpu-offline-guide") + ".open && offlineGuideOpen"), "operator opens offline guide");
      await evaluate("renderTimed(true)");
      assert.equal(await evaluate("document.activeElement.id"), "gpu-offline-guide-toggle");
      assert.equal(await evaluate(byID("gpu-offline-guide") + ".open"), true);
      assert.equal(await evaluate(`(() => {
        const commands = [...document.querySelectorAll(".gpu-offline-command code")];
        const guide = document.querySelector(".gpu-offline-guide");
        const back = ${byID("gpu-reference-return")};
        return commands.length === 2 && commands.every(c => c.scrollWidth <= c.clientWidth &&
          !/fixture-uid|consumer-fixture-node|TOKEN|cluster-fixture/.test(c.textContent)) &&
          guide.innerText.includes("命令不使用当前页面的节点、资源名或筛选参数。") &&
          back.getBoundingClientRect().height >= 44 && back.getBoundingClientRect().right <= document.documentElement.clientWidth &&
          document.documentElement.scrollWidth <= document.documentElement.clientWidth;
      })()`), true, "private offline guide uses static commands and fits the narrow phone");
      await evaluate(byID("gpu-reference-return") + ".focus();renderTimed(true)");
      assert.equal(await evaluate("document.activeElement.id"), "gpu-reference-return");
      await send("Input.dispatchKeyEvent", {...diagEnter, type:"keyDown", text:"\r", unmodifiedText:"\r"});
      await send("Input.dispatchKeyEvent", {...diagEnter, type:"keyUp"});
      assert.equal(await evaluate("document.activeElement.id"), "gpu-detail-reference-action");
      assert.equal((await evidence("#view .gpu-detail"))[0]["resourceVersion"], "43");
      assert.equal(await evaluate(byID("record-comparison") + ".value"), "LOWER");
      assert.equal(await evaluate("!liveBusy && liveGPUReferences === null"), true);
      await send("Emulation.setDeviceMetricsOverride", {width:390,height:844,deviceScaleFactor:1,mobile:false});
      await until(() => evaluate("innerWidth === 390"), "restore narrow Live viewport");
      console.log("installed_live_gpu_detail_diagnostics=PASS return=verified keyboard=verified static_commands=verified guide_expansion=verified no_implicit_read=verified mobile=320 physical_gpu=false");
      console.log("installed_live_gpu_comparison=PASS equal=verified denial=cleared recovery=verified drilldown=verified physical_gpu=false");
      await evaluate(byID("gpu-owner-link") + ".click()");
      const owner = (await evidence("#view .node-detail"))[0];
      await assertCompactTable("record-table-集群节点", nodeLabels);
      await assertCompactTable("record-table-关联-GPU-资源上报", associatedLabels);
      assert.equal(owner["Node UID"], "fixture-uid");
      assert.equal(owner["resourceVersion"], "43");
      assert.equal(owner["项目"], "project-fixture");
      // Inject a one-shot browser-side session transport response, not a
      // Kubernetes error or a change to the server's actual session. The
      // installed fixture must record no Node read for this failed fence.
      await evaluate(`(() => {
        const fetchOriginal = window.fetch;
        window.fetch = function(path, options) {
          if (path === "/api/v1/console/session") {
            window.fetch = fetchOriginal;
            return Promise.resolve(new Response("PRIVATE_SESSION_MARKER", {status: 503}));
          }
          return fetchOriginal.call(this, path, options);
        };
        ${byID("refresh")}.click();
      })()`);
      await until(async () => (await connection())?.includes("Console 会话读取或验证失败"), "installed Live session fence failure");
      assert.deepEqual(await connectionChecks(), ["未确认", "未确认"]);
      assert.equal(await evaluate(byID("live-recovery-title") + ".textContent"), "Console 会话未确认");
      assert.equal(await evaluate('document.querySelector(".preflight-guide") === null'), true);
      const sessionFailedView = await view();
      for (const privateValue of ["PRIVATE_SESSION_MARKER", "fixture-uid", "consumer-fixture-node", "SOURCE_PERMISSION", "-check-node-source"]) {
        assert.ok(!sessionFailedView.includes(privateValue), "session failure retained " + privateValue);
      }
      await evaluate(byID("live-recovery-action") + ".click()");
      await until(async () => (await connection()) === "Live 数据已验证", "installed Live session fence recovery");
      assert.deepEqual(await connectionChecks(), ["已校验", "读取成功"]);
      assert.ok((await view()).includes("consumer-fixture-node"));
      await evaluate(`document.querySelector('[data-page="dashboard"]').click()`);
      assert.equal(await evaluate(byID("dashboard-gpu-nodes-action") + ".textContent"), "查看 GPU 上报节点（1）");
      await evaluate(byID("dashboard-gpu-nodes-action") + ".focus();renderTimed(true)");
      assert.equal(await evaluate("document.activeElement.id"), "dashboard-gpu-nodes-action");
      await evaluate(byID("dashboard-gpu-nodes-action") + ".click()");
      assert.equal(await evaluate(byID("record-node-gpu") + ".value"), "CURRENT");
      assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 1 / 1 · 显示 1–1");
      assert.equal(await evaluate("document.activeElement.id"), "record-node-gpu");
      assert.equal(await evaluate("!liveBusy && liveGPUReferences === null"), true);
      await evaluate(`document.querySelector('[data-page="dashboard"]').click()`);
      console.log("installed_live_gpu_node_task=PASS current_owner=verified no_implicit_read=verified mobile=verified");
      assert.equal(await evaluate(`(() => {
        const previous = ${byID("dashboard-gpu-reference-action")};
        previous.focus();
        renderTimed(true);
        const current = ${byID("dashboard-gpu-reference-action")};
        previous.click();
        return previous !== current && !previous.isConnected && document.activeElement === current &&
          state.page === "dashboard" && !liveBusy && current.getBoundingClientRect().height >= 44 &&
          document.documentElement.scrollWidth <= innerWidth;
      })()`), true, "Live dashboard reference shortcut survives repaint and rejects detached action");
      const refEnter = {key:"Enter", code:"Enter", windowsVirtualKeyCode:13, nativeVirtualKeyCode:13};
      await send("Input.dispatchKeyEvent", {...refEnter, type:"keyDown", text:"\r", unmodifiedText:"\r"});
      await send("Input.dispatchKeyEvent", {...refEnter, type:"keyUp"});
      assert.equal(await evaluate("document.activeElement.id"), "gpu-reference-action", "dashboard shortcut focuses explicit read");
      assert.ok((await view()).includes("尚未读取本次快照的引用"));
      assert.equal(await evaluate("!liveBusy && liveGPUReferences === null"), true, "navigation must not read references");
      assert.equal(await evaluate(`(() => {
        const previous = ${byID("gpu-reference-action")};
        previous.focus();
        renderTimed(true);
        const current = ${byID("gpu-reference-action")};
        previous.click();
        return previous !== current && !previous.isConnected &&
          document.activeElement === current && !liveBusy;
      })()`), true, "passive GPU reference repaint preserves focus and rejects detached action");
      await evaluate('document.querySelector("#record-table-GPU-资源记录 .node-detail-link").click()');
      await evaluate(byID("gpu-detail-reference-action") + ".click()");
      assert.equal(await evaluate("document.activeElement.id"), "gpu-reference-action");
      await send("Input.dispatchKeyEvent", {...refEnter, type:"keyDown", text:"\r", unmodifiedText:"\r"});
      await send("Input.dispatchKeyEvent", {...refEnter, type:"keyUp"});
      await until(async () => (await view()).includes("未启用或入口不可用"), "installed default-off GPU reference route");
      assert.equal(await evaluate("document.activeElement.id"), "gpu-reference-action", "explicit GPU reference read restores focus");
      assert.equal(await evaluate(byID("gpu-reference-return") + " !== null"), true, "same report identity may be reopened after explicit read");
      await evaluate(byID("gpu-reference-return") + ".click()");
      assert.equal(await evaluate("document.activeElement.id"), "gpu-detail-reference-action");
      assert.equal((await evidence("#view .gpu-detail"))[0]["所属 Node UID（非设备 UID）"], "fixture-uid");
      assert.ok((await view()).includes("consumer-fixture-node") && !(await view()).includes("同资源插件引用"));
      assert.ok((await view()).includes("下一次自动或手动刷新会清除"));
      assert.equal(await evaluate(byID("gpu-reference-action") + ".getBoundingClientRect().height >= 44 && document.documentElement.scrollWidth <= innerWidth"), true);
      console.log("installed_live_gpu_reference_shortcut=PASS dashboard=verified keyboard=verified no_implicit_read=verified detached=denied mobile=verified");
      console.log("installed_live_gpu_reference_ui=PASS default_off=verified explicit_read=verified mobile=verified no_counts=verified");
      await evaluate(byID("logout") + ".click()");
      await until(async () => (await connection()) === "已退出登录", "installed Live logout");
      assert.deepEqual(await connectionChecks(), ["需登录", "未确认"]);
      assert.equal(await evaluate(byID("live-recovery-title") + ".textContent"), "登录后查看资源");
      assert.ok(!(await view()).includes("fixture-uid") && !(await view()).includes("consumer-fixture-node"));
      assert.equal(await evaluate(byID("gpu-reference-return") + " === null && " + byID("gpu-detail-reference-action") + " === null && document.querySelector('.gpu-offline-guide') === null"), true);
      assert.equal(await evaluate('fetch("/api/v1/console/session", {cache:"no-store"}).then(r=>r.status)'), 401);
      assert.equal(await evaluate("localStorage.length + sessionStorage.length"), 0);
      assert.equal(await evaluate("location.href"), origin + "/");
      assert.deepEqual(exceptions, [], "uncaught browser exceptions");
      console.log("installed_live_node_mobile=PASS clusters=verified associated_gpu=verified touch=verified");
      console.log("installed_live_group_drilldown=PASS single_type=verified exact_filter=verified");
      console.log("installed_live_chromium=PASS upstream=fixture tls=verified rotation=verified recovery=verified logout=verified physical_gpu=false");
      console.log("installed_live_recovery_ui=PASS sign_in_action=verified mobile=verified retry_action=verified keyboard_focus=verified");
      console.log("installed_live_source_diagnostics_ui=PASS rbac_hint=verified redaction=verified recovery=verified");
      console.log("installed_live_connection_checks=PASS session_fence=verified source_failure=separated preflight_hint=verified mobile=verified recovery=verified logout=cleared");
      console.log("installed_live_session_failure_ui=PASS injected_session_http503=verified source_hint=absent redaction=verified recovery=verified");
      return;
    }
    await until(async () => (await connection())?.includes("未登录或会话已过期，请登录"), "anonymous login guidance");
    assert.equal(await evaluate(byID("connection") + '.classList.contains("waiting")'), true);
    assert.equal(await evaluate(byID("connection") + '.classList.contains("error")'), false);
    assert.ok((await view()).includes("未登录或会话已过期") && (await view()).includes("没有模拟数据回退"));
    assert.equal(await evaluate("document.body.dataset.mode"), "live");
    assert.ok(!(await view()).includes("browser-live-node"));
    await send("Emulation.setDeviceMetricsOverride", { width: 390, height: 844, deviceScaleFactor: 1, mobile: false });
    await until(() => evaluate("innerWidth === 390"), "narrow login viewport");
    assert.equal(await evaluate(`(() => {
      const form = document.getElementById("login-form");
      const username = document.getElementById("username");
      const password = document.getElementById("password");
      const login = document.getElementById("login");
      const logout = document.getElementById("logout");
      const box = form.getBoundingClientRect();
      return form.method === "post" && !form.checkValidity() &&
        login.type === "submit" && logout.type === "button" &&
        [username, password, login, logout].every(control => {
          const rect = control.getBoundingClientRect();
          return rect.left >= box.left && rect.right <= box.right && rect.height >= 38;
        }) && username.getBoundingClientRect().bottom < password.getBoundingClientRect().top &&
        document.documentElement.scrollWidth <= innerWidth;
    })()`), true, "mobile login form keeps labeled controls within the viewport");
    await evaluate(byID("username") + '.value="admin";' + byID("password") + '.value="wrong-fixture-password";' + byID("login") + ".click()");
    await until(async () => (await connection())?.includes("用户名或密码不正确"), "wrong password guidance");
    assert.equal(await evaluate(byID("password") + ".value"), "");
    assert.equal(await evaluate(byID("connection") + '.classList.contains("error")'), true);
    assert.ok((await view()).includes("用户名或密码不正确") && !(await view()).includes("browser-live-node"));
    await evaluate(byID("password") + '.value="browser-fixture-password";' + byID("password") + ".focus()");
    // Send real browser keyboard input so the native submit behavior, not a
    // synthetic click or submit event, is subject to the acceptance check.
    const enter = { key: "Enter", code: "Enter", windowsVirtualKeyCode: 13, nativeVirtualKeyCode: 13 };
    await send("Input.dispatchKeyEvent", { ...enter, type: "keyDown", text: "\r", unmodifiedText: "\r" });
    await send("Input.dispatchKeyEvent", { ...enter, type: "keyUp" });
    await until(async () => (await connection()) === "Live 数据已验证", "authenticated live observation");
    assert.equal(await evaluate(byID("connection") + '.classList.contains("waiting") || ' + byID("connection") + '.classList.contains("error")'), false);
    assert.equal(await evaluate("location.href"), origin + "/", "login must not navigate");
    await send("Emulation.clearDeviceMetricsOverride");
    assert.equal(await evaluate(byID("password") + ".value"), "");
    assert.ok((await view()).includes("browser-live-node"));
    assert.ok((await view()).includes("按资源名查看"), "dashboard must not sum different resource units");
    await evaluate('document.querySelector(\'[data-page="clusters"]\').click()');
    assert.ok((await view()).includes("browser-live-node"));
    const nodes = await evidence("#view .panel tbody tr");
    assert.equal(nodes.length, 1);
    assert.equal(nodes[0]["Node UID"], "uid-live");
    assertProvenance(nodes[0]);
    assert.ok((await view()).includes("来源报告节点 Ready；不证明 GPU 可用。"));
    await send("Emulation.setDeviceMetricsOverride", { width: 390, height: 844, deviceScaleFactor: 1, mobile: false });
    await until(() => evaluate("innerWidth === 390"), "narrow Live node viewport");
    await assertCompactTable("record-table-集群节点", nodeLabels);
    await send("Emulation.clearDeviceMetricsOverride");
    // Force the real browser's presentation clock across the fixture's
    // observation expiry during one synchronous repaint, then restore it.
    const expiry = Date.parse(nodes[0]["有效截止（原始时间）"]);
    const expiryFrame = await evaluate(`(() => {
      const original = Date.now;
      let reads = 0;
      const frame = () => ({
        metrics: Array.from(document.querySelectorAll("#view .metric-value"), e => e.textContent),
        status: document.querySelector("#view tbody .pill").textContent,
        diagnostic: document.querySelector("#view tbody .diagnostic-text").textContent,
      });
      try {
        Date.now = () => ++reads <= 2 ? ${expiry - 1} : ${expiry};
        renderTimed(true);
        const before = frame();
        Date.now = () => ${expiry};
        renderTimed(true);
        return {before, after: frame()};
      } finally {
        Date.now = original;
        renderTimed(true);
      }
    })()`);
    assert.deepEqual(expiryFrame, {
      before: {metrics: ["1", "1", "0"], status: "正常", diagnostic: "来源报告节点 Ready；不证明 GPU 可用。"},
      after: {metrics: ["1", "0", "1"], status: "观察过期", diagnostic: "观察已过期；刷新以获取最新状态。"},
    }, "one clock instant for metrics, status and diagnosis");
    const nodeTrigger = await evaluate('document.querySelector("#view .node-detail-link").id');
    assert.ok(nodeTrigger.startsWith("node-record-"));
    await evaluate(byID(nodeTrigger) + ".click()");
    assert.equal(await evaluate("document.activeElement.id"), "node-detail-close");
    await evaluate(byID("node-detail-close") + ".click()");
    assert.equal(await evaluate("document.activeElement.id"), nodeTrigger);
    await evaluate('document.querySelector(\'[data-page="gpus"]\').click()');
    const gpu = await view();
    assert.ok(gpu.includes("nvidia.com/gpu") && gpu.includes("Allocatable") && gpu.includes("不代表空闲 GPU"), "GPU resource rendering");
    const metrics = await evaluate('Array.from(document.querySelectorAll("#view .metric-value"), e => e.textContent)');
    assert.deepEqual(metrics, ["3", "按资源名查看", "按资源名查看"], "three distinct resource types, no cross-unit sum");
    const rows = await evaluate('Array.from(document.querySelectorAll("#record-table-按资源名汇总 tbody tr"), row => Array.from(row.cells, cell => cell.lastElementChild.textContent))');
    assert.deepEqual(rows, [
      ["huawei.com/Ascend910", "1", "2", "1", "查看明细"],
      ["nvidia.com/gpu", "1", "4", "3", "查看明细"],
      ["nvidia.com/mig-1g.10gb", "1", "8", "6", "查看明细"],
    ], "exact per-type resource counts in the authenticated UI");
    const gpuEvidence = await evidence("#view .panel:last-of-type tbody tr");
    assert.equal(gpuEvidence.length, 3);
    for (const fields of gpuEvidence) {
      assert.equal(fields["所属 Node UID（非设备 UID）"], "uid-live");
      assert.equal(fields["集群"], "cluster-a");
      assert.equal(fields["源诊断码"], "NODE_ALLOCATABLE_NOT_FREE_CAPACITY");
      assertProvenance(fields);
    }
    assert.ok((await view()).includes("仅上报资源总量；不能确认空闲或物理设备状态。"));
    const gpuExpiryFrame = await evaluate(`(() => {
      const original = Date.now;
      let reads = 0;
      const frame = () => ({
        totals: Array.from(document.querySelectorAll("#record-table-按资源名汇总 tbody tr"), row =>
          [row.cells[2].lastElementChild.textContent, row.cells[3].lastElementChild.textContent]),
        statuses: Array.from(document.querySelectorAll("#view .panel:last-of-type tbody .pill"), e => e.textContent),
      });
      try {
        Date.now = () => ++reads <= 2 ? ${expiry - 1} : ${expiry};
        renderTimed(true);
        const before = frame();
        Date.now = () => ${expiry};
        renderTimed(true);
        return {before, after: frame()};
      } finally {
        Date.now = original;
        renderTimed(true);
      }
    })()`);
    assert.deepEqual(gpuExpiryFrame, {
      before: {totals: [["2","1"], ["4","3"], ["8","6"]], statuses: ["观察有效", "观察有效", "观察有效"]},
      after: {totals: Array(3).fill(["观察过期","观察过期"]), statuses: Array(3).fill("观察过期")},
    }, "resource totals and raw row freshness agree across the boundary");
    assert.equal(await evaluate('getComputedStyle(document.getElementById("record-filter")).display === "none"'), false);
    await send("Emulation.setDeviceMetricsOverride", { width: 390, height: 844, deviceScaleFactor: 1, mobile: false });
    await until(() => evaluate("innerWidth === 390"), "narrow GPU viewport");
    const narrow = await evaluate(`(() => {
      const tables = [...document.querySelectorAll("#view .table-wrap")];
      const detail = tables.at(-1);
      return {
        noHorizontalScroll: tables.length === 2 && tables.every(table => table.scrollWidth <= table.clientWidth),
        visibleLabels: [...detail.querySelectorAll("tbody tr:first-child .compact-label")]
          .filter(label => getComputedStyle(label).display !== "none").map(label => label.textContent),
      };
    })()`);
    assert.deepEqual(narrow, {
      noHorizontalScroll: true,
      visibleLabels: ["资源名", "节点", "身份与来源", "容量", "Allocatable", "观察新鲜度", "诊断", "观察窗口"],
    }, "GPU provenance and diagnostics must fit the narrow viewport");
    assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 3 / 3 · 显示 1–3");
    assert.equal(await evaluate(byID("record-prev") + ".disabled && " + byID("record-next") + ".disabled"), true);
    const resourceChoices = () => evaluate('Array.from(document.getElementById("record-resource").options, option => option.value)');
    const selectResource = name => evaluate(byID("record-resource") + ".value=" + JSON.stringify(name) + ";" +
      byID("record-resource") + '.dispatchEvent(new Event("change", {bubbles:true}))');
    assert.deepEqual(await resourceChoices(), ["", "huawei.com/Ascend910", "nvidia.com/gpu", "nvidia.com/mig-1g.10gb"]);
    assert.equal(await evaluate(byID("record-resource") + ".getBoundingClientRect().right <= innerWidth"), true);
    await evaluate(byID("record-resource") + ".focus()");
    await selectResource("nvidia.com/gpu");
    assert.equal(await evaluate("document.activeElement.id"), "record-resource");
    assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 1 / 3 · 显示 1–1");
    assert.deepEqual(await evaluate('Array.from(document.querySelectorAll("#view .panel:last-of-type tbody tr"), row => row.cells[0].lastElementChild.textContent)'), ["nvidia.com/gpu"]);
    await evaluate(byID("record-query") + '.focus();' + byID("record-query") + '.value="MIG";' +
      byID("record-query") + '.dispatchEvent(new Event("input", {bubbles:true}))');
    assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 0 / 3");
    await selectResource("nvidia.com/mig-1g.10gb");
    assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 1 / 3 · 显示 1–1");
    assert.equal(await evaluate("document.activeElement.id"), "record-query");
    assert.deepEqual(await evaluate('Array.from(document.querySelectorAll("#view .panel:last-of-type tbody tr"), row => row.cells[0].lastElementChild.textContent)'), ["nvidia.com/mig-1g.10gb"]);
    assert.deepEqual(await evaluate('Array.from(document.querySelectorAll("#view .metric-value"), e => e.textContent)'), metrics);
    assert.deepEqual(await evaluate('Array.from(document.querySelectorAll("#record-table-按资源名汇总 tbody tr"), row => Array.from(row.cells, cell => cell.lastElementChild.textContent))'), rows);
    await evaluate(byID("record-status") + '.value="STALE";' + byID("record-status") + '.dispatchEvent(new Event("change", {bubbles:true}))');
    assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 0 / 3");
    assert.ok((await view()).includes("没有符合筛选条件的记录"));
    assert.equal(await evaluate(byID("record-empty-refresh") + " === null"), true);
    await evaluate(byID("record-empty-reset") + ".focus();renderTimed(true)");
    assert.equal(await evaluate("document.activeElement.id"), "record-empty-reset");
    await evaluate(byID("record-empty-reset") + ".click()");
    assert.equal(await evaluate("document.activeElement.id"), "record-table-GPU-资源记录");
    assert.equal(await evaluate(byID("record-query") + ".value"), "");
    assert.equal(await evaluate(byID("record-status") + ".value"), "ALL");
    assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 3 / 3 · 显示 1–3");
    assert.equal(await evaluate(byID("record-resource") + ".value"), "");
    assert.equal((await evidence("#view .panel:last-of-type tbody tr")).length, 3);
    // The upstream narrow GPU layout remains compact. In a wider viewport
    // where the table does scroll, exercise the timer's passive repaint.
    await send("Emulation.setDeviceMetricsOverride", { width: 720, height: 844, deviceScaleFactor: 1, mobile: false });
    await until(() => evaluate("innerWidth === 720"), "wide GPU viewport");
    const resourceTable = byID("record-table-GPU-资源记录");
    const layout = await evaluate(`(() => {
      const table = ${resourceTable};
      return {width: window.innerWidth, documentWidth: document.documentElement.scrollWidth,
        tableWidth: table.clientWidth, tableScrollWidth: table.scrollWidth,
        focusable: table.tabIndex === 0, label: table.getAttribute("aria-label")};
    })()`);
    assert.ok(layout.documentWidth <= layout.width, "no page-level horizontal overflow");
    assert.ok(layout.tableScrollWidth > layout.tableWidth && layout.focusable);
    assert.ok(layout.label.includes("表格可横向滚动"));
    const position = await evaluate(`(() => {
      const table = ${resourceTable};
      table.focus({preventScroll:true});
      table.scrollLeft = 120;
      const before = table.scrollLeft;
      renderTimed(true);
      return {before, after: ${resourceTable}.scrollLeft, focus: document.activeElement.id};
    })()`);
    assert.ok(position.before > 0 && position.after === position.before);
    assert.equal(position.focus, "record-table-GPU-资源记录");
    const focusedRow = await evaluate(`(() => {
      const row = document.querySelector("#view .node-detail-link");
      row.focus({preventScroll:true});
      const id = row.id;
      renderTimed(true);
      return {id, focused: document.activeElement.id};
    })()`);
    assert.ok(focusedRow.id.startsWith("gpu-report-") && focusedRow.focused === focusedRow.id);
    await send("Emulation.clearDeviceMetricsOverride");
    await evaluate('Array.from(document.querySelectorAll("#view .node-detail-link")).find(b => b.textContent === "nvidia.com/gpu").click()');
    assert.equal(await evaluate("document.activeElement.id"), "gpu-detail-close");
    const gpuDetail = await evaluate('document.querySelector(".gpu-detail").textContent');
    assert.ok(gpuDetail.includes("uid-live") && gpuDetail.includes("GPU 资源上报详情") && gpuDetail.includes("非物理设备状态"));
    await evaluate(byID("gpu-owner-link") + ".click()");
    assert.equal(await evaluate(byID("page-title") + ".textContent"), "集群与节点");
    assert.equal(await evaluate("document.activeElement.id"), "node-detail-close");
    const associated = await evaluate('Array.from(document.querySelectorAll(".associated-reports tbody tr"), row => Array.from(row.cells, cell => cell.lastElementChild.textContent))');
    assert.deepEqual(associated.sort((a,b) => a[0].localeCompare(b[0])), [
      ["huawei.com/Ascend910", "2", "1", "观察有效"],
      ["nvidia.com/gpu", "4", "3", "观察有效"],
      ["nvidia.com/mig-1g.10gb", "8", "6", "观察有效"],
    ]);
    await evaluate('Array.from(document.querySelectorAll(".associated-reports .node-detail-link")).find(b => b.textContent === "nvidia.com/mig-1g.10gb").click()');
    assert.equal(await evaluate("document.activeElement.id"), "gpu-detail-close");
    assert.equal(await evaluate(byID("page-title") + ".textContent"), "GPU 资源上报");
    assert.ok((await evaluate('document.querySelector(".gpu-detail").textContent')).includes("nvidia.com/mig-1g.10gb"));
    await evaluate(byID("gpu-detail-close") + ".click()");
    assert.equal(await evaluate(byID("page-title") + ".textContent"), "集群与节点");
    assert.equal(await evaluate('document.activeElement.closest(".associated-reports") !== null && document.activeElement.textContent === "nvidia.com/mig-1g.10gb"'), true);
    assert.equal(await evaluate('document.querySelector(".gpu-detail") === null'), true);
    await evaluate('document.querySelector(\'[data-page="gpus"]\').click()');
    await evaluate(byID("record-query") + '.value="nvidia.com/gpu";' + byID("record-query") + '.dispatchEvent(new Event("input", {bubbles:true}))');
    await selectResource("nvidia.com/gpu");
    await evaluate('document.querySelector("#view .node-detail-link").click()');
    assert.ok((await view()).includes("GPU 资源上报详情"));
    // Inspect the pending read synchronously, before any network response
    // can settle. This exposes disabled-input blur in the real browser.
    const duringRead = await evaluate(`(() => {
      const password = document.getElementById("password");
      password.value = "draft";
      password.focus({preventScroll:true});
      password.setSelectionRange(5, 5);
      document.getElementById("refresh").click();
      return {
        enabled: !password.disabled && !document.getElementById("username").disabled,
        focused: document.activeElement === password,
        cursor: password.selectionStart,
        actionsLocked: ["login", "logout", "refresh"].every(id => document.getElementById(id).disabled),
        dataCleared: !document.getElementById("view").textContent.includes("uid-live"),
      };
    })()`);
    assert.deepEqual(duringRead, { enabled: true, focused: true, cursor: 5, actionsLocked: true, dataCleared: true });
    await send("Input.insertText", { text: "-edited" });
    await until(async () => (await connection()) === "Live 数据已验证" &&
      (await evaluate(byID("record-count") + ".textContent")) === "匹配 51 / 53 · 显示 51–51", "verified refresh follows selected GPU to page two");
    assert.equal(await evaluate("document.activeElement.id"), "password");
    assert.equal(await evaluate(byID("password") + ".value"), "draft-edited");
    assert.equal(await evaluate(byID("record-query") + ".value"), "nvidia.com/gpu");
    assert.equal(await evaluate(byID("record-resource") + ".value"), "nvidia.com/gpu");
    const refreshed = await evidence("#view .gpu-detail");
    assert.equal(refreshed.length, 1);
    assert.equal(refreshed[0]["所属 Node UID（非设备 UID）"], "uid-live");
    assert.equal(refreshed[0]["resourceVersion"], "43");
    assert.equal(refreshed[0]["来源版本"], "43");
    assert.equal(refreshed[0]["Capacity（上报）"], "4");
    assert.equal(await evaluate(byID("record-prev") + ".disabled"), false);
    assert.equal(await evaluate(byID("record-next") + ".disabled"), true);
    // The second page has a single result, but its bottom pager still
    // navigates back to the full page without returning to the toolbar.
    await send("Emulation.setDeviceMetricsOverride", { width: 390, height: 844, deviceScaleFactor: 1, mobile: false });
    await until(() => evaluate("innerWidth === 390"), "narrow paginated GPU viewport");
    const bottomPrev = byID("record-bottom-prev");
    const bottomNext = byID("record-bottom-next");
    const bottomCount = () => evaluate('document.querySelector(".record-bottom-count").textContent');
    assert.equal(await bottomCount(), "匹配 51 / 53 · 显示 51–51");
    assert.equal(await evaluate(bottomNext + ".disabled && !" + bottomPrev + ".disabled"), true);
    assert.equal(await evaluate(`(() => {
      const prev = ${bottomPrev}.getBoundingClientRect();
      const next = ${bottomNext}.getBoundingClientRect();
      return prev.height >= 44 && next.height >= 44 && prev.left >= 0 && next.right <= innerWidth &&
        document.documentElement.scrollWidth <= innerWidth;
    })()`), true, "bottom pager fits on a phone");
    await evaluate(bottomPrev + ".focus();renderTimed(true)");
    assert.equal(await evaluate("document.activeElement.id"), "record-bottom-prev");
    await evaluate(bottomPrev + ".click()");
    assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 51 / 53 · 显示 1–50");
    assert.equal(await bottomCount(), "匹配 51 / 53 · 显示 1–50");
    assert.equal(await evaluate(bottomPrev + ".disabled && !" + bottomNext + ".disabled"), true);
    assert.equal(await evaluate("document.activeElement.id"), "record-table-GPU-资源记录");
    assert.equal(await evaluate('document.querySelectorAll("#view .panel:last-of-type tbody tr").length'), 50);
    assert.equal(await evaluate('document.querySelector(".gpu-detail") === null'), true);
    await evaluate(bottomNext + ".scrollIntoView({block:'center'});" + bottomNext + ".click()");
    assert.equal(await bottomCount(), "匹配 51 / 53 · 显示 51–51");
    assert.equal(await evaluate(byID("record-count") + ".textContent"), "匹配 51 / 53 · 显示 51–51");
    assert.equal(await evaluate("document.activeElement.id"), "record-table-GPU-资源记录");
    assert.equal(await evaluate(`(() => {
      const box = document.activeElement.getBoundingClientRect();
      return box.top < innerHeight && box.bottom > 0;
    })()`), true, "next page is in the viewport");
    assert.equal(await evaluate(byID("record-resource") + ".value"), "nvidia.com/gpu");
    assert.equal(await evaluate(byID("record-query") + ".value"), "nvidia.com/gpu");
    await evaluate('document.querySelector("#view .panel:last-of-type .node-detail-link").click()');
    assert.equal((await evidence("#view .gpu-detail"))[0]["所属 Node UID（非设备 UID）"], "uid-live");
    console.log("live_console_bottom_pagination=PASS previous_next=verified exact_filter=preserved focus=verified mobile=verified");
    // Replace the actual server session via the same-origin login API, as
    // another tab could. No UI login handler or visibility transition can
    // clear the existing choices on our behalf. The next read is authorized
    // for the same project and includes the same owner/counter identities.
    assert.equal(await evaluate(`(async () => {
      const response = await fetch("/api/v1/console/login", {
        method: "POST", cache: "no-store", credentials: "same-origin",
        redirect: "error", headers: {"Content-Type": "application/json"},
        body: JSON.stringify({ username: "admin", password: "browser-fixture-password" })
      });
      return response.ok && (await response.json()).authenticated === true;
    })()`), true, "replace fixture session");
    await evaluate(byID("refresh") + ".click()");
    await until(async () => (await connection()) === "Live 数据已验证" &&
      (await evaluate(byID("record-count") + ".textContent")) === "匹配 3 / 3 · 显示 1–3", "new session reads without previous filters");
    assert.equal(await evaluate(byID("record-bottom-next") + " === null"), true);
    assert.equal(await evaluate(byID("record-query") + ".value"), "");
    assert.equal(await evaluate(byID("record-resource") + ".value"), "");
    assert.equal(await evaluate(byID("record-status") + ".value"), "ALL");
    assert.equal(await evaluate('document.querySelector(".gpu-detail") === null'), true);
    assert.ok((await view()).includes("uid-live"), "new authorized data remains visible");
    await selectResource("nvidia.com/gpu");
    await evaluate('document.querySelector("#view .node-detail-link").click()');
    assert.ok((await view()).includes("GPU 资源上报详情"));
    await evaluate(byID("refresh") + ".click()");
    await until(async () => (await connection())?.includes("Live 数据读取或验证失败，请刷新重试"), "upstream denial");
    assert.equal(await evaluate(byID("connection") + '.classList.contains("error")'), true);
    assert.ok(!(await view()).includes("GPU 资源上报详情"), "failed read must close GPU detail");
    assert.ok(!(await view()).includes("nvidia.com/gpu"), "old resource retained");
    assert.ok(!(await view()).includes("browser-live-node"), "old node retained");
    assert.ok(!(await view()).includes("uid-live"), "old node identity retained");
    assert.equal(await evaluate(byID("record-query") + ".value"), "");
    assert.deepEqual(await resourceChoices(), [""]);
    assert.equal(await evaluate(byID("record-resource-field") + ".hidden"), true);
    assert.equal(await evaluate(byID("record-filter") + ".hidden"), true);
    assert.ok((await view()).includes("没有模拟数据回退"), "missing no-fallback warning");
    await evaluate(byID("live-recovery-action") + ".click()");
    await until(async () => (await connection()) === "Live 数据已验证" &&
      (await evaluate(byID("record-count") + ".textContent")) === "匹配 0 / 0", "verified empty inventory after upstream recovery");
    assert.ok((await view()).includes("本次快照没有 GPU 资源上报"));
    assert.ok((await view()).includes("未上报不代表物理 GPU 为零"));
    assert.equal(await evaluate(byID("record-empty-reset") + " === null"), true);
    assert.equal(await evaluate(byID("record-empty-refresh") + ".getBoundingClientRect().height >= 44"), true);
    await evaluate('document.querySelector(\'[data-page="dashboard"]\').click()');
    assert.ok((await view()).includes("本次快照没有节点上报"));
    assert.ok((await view()).includes("当前未观察到节点"));
    await evaluate(byID("dashboard-gpu-reference-action") + ".click()");
    assert.equal(await evaluate("document.activeElement.id"), "gpu-reference-action");
    assert.ok((await view()).includes("尚未读取本次快照的引用"));
    assert.equal(await evaluate("!liveBusy && liveGPUReferences === null"), true);
    await evaluate('document.querySelector(\'[data-page="clusters"]\').click()');
    assert.ok((await view()).includes("本次快照没有节点上报"));
    await evaluate('document.querySelector(\'[data-page="gpus"]\').click()');
    await evaluate(byID("record-empty-refresh") + ".click()");
    await until(async () => (await connection()) === "Live 数据已验证" &&
      (await evaluate(byID("record-count") + ".textContent")) === "匹配 3 / 3 · 显示 1–3", "empty-state retry reads new evidence");
    assert.equal(await evaluate(byID("record-empty-refresh") + " === null"), true);
    assert.ok((await view()).includes("uid-live"));
    console.log("live_console_empty_recovery=PASS filtered=verified empty=verified retry=verified");
    assert.ok((await view()).includes("尚未读取"));
    await evaluate(byID("gpu-reference-action") + ".click()");
    await until(async () => (await view()).includes("引用已匹配"), "explicit matched GPU references");
    assert.ok((await view()).includes("同资源插件引用") && (await view()).includes("命名空间 Claim 引用"));
    assert.deepEqual(await evaluate('Array.from(document.querySelectorAll(".gpu-reference-counts .metric-value"), el => el.textContent)'), ["2", "1"]);
    assert.ok((await view()).includes("并非物理设备数量"));
    assert.ok((await view()).includes("下一次自动或手动刷新会清除"));
    await evaluate(byID("gpu-reference-action") + ".click()");
    await until(async () => (await view()).includes("证据过期"), "GPU reference evidence expired");
    assert.equal(await evaluate('document.querySelector(".gpu-reference-counts") === null'), true);
    console.log("live_console_gpu_reference_ui=PASS explicit_read=verified matched_counts=verified stale_cleared=verified physical_gpu=false");
    await evaluate(byID("logout") + ".click()");
    await until(async () => (await connection()) === "已退出登录", "logout");
    assert.equal(await evaluate(byID("connection") + '.classList.contains("waiting") && !' + byID("connection") + '.classList.contains("error")'), true);
    assert.equal(await evaluate(byID("password") + ".value"), "");
    assert.equal(await evaluate('fetch("/api/v1/console/session", {cache:"no-store"}).then(r=>r.status)'), 401);
    assert.equal(await evaluate("localStorage.length + sessionStorage.length"), 0);
    assert.deepEqual(exceptions, [], "uncaught browser exceptions");
    console.log("live_console_chromium=PASS upstream=fixture physical_gpu=false");
  } catch (error) {
    if (!ready) console.error("Chromium startup failed; stderr tail:", stderr || "(empty)");
    throw error;
  } finally {
    if (ws) ws.close();
    child.kill();
    await Promise.race([closed, sleep(3000)]);
    await fs.rm(profile, { recursive: true, force: true, maxRetries: 3 });
  }
}

main().catch(error => { console.error(error.message); process.exitCode = 1; });
