// Actual built React assets served by Go, against its real read-only handlers.
// Demo is synthetic; Live uses the actual session and inventory adapter with a
// disposable Kubernetes HTTPS fixture, not a real cluster or physical GPU.
import assert from "node:assert/strict";
import { launchChromium, until } from "./chromium.mjs";
import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";

const [chrome, mode, origin, pin, delivery] = process.argv.slice(2);
assert.ok(delivery === undefined || delivery === "embedded");
const embedded = delivery === "embedded";
assert.ok(mode === "demo" || mode === "live");
assert.match(origin, mode === "live" ? /^https:\/\/127\.0\.0\.1:\d+$/ : /^http:\/\/127\.0\.0\.1:\d+$/);
assert.equal(Boolean(pin), mode === "live");

const browser = await launchChromium(chrome, pin || undefined);
const { send, evaluate, contains, absent, click, exceptions, fillLogin } = browser;
const status = (path, options = {}) => evaluate(`fetch(${JSON.stringify(path)}, ${JSON.stringify(options)}).then(r => r.status)`);
const rows = () => evaluate(`[...document.querySelectorAll("tbody tr")].map(row => [...row.cells].map(cell => cell.innerText))`);

async function searchResources(query) {
  await evaluate(`(() => {
    const input = document.querySelector('.resource-search input');
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set;
    setter.call(input, ${JSON.stringify(query)});
    input.dispatchEvent(new Event("input", { bubbles: true }));
  })()`);
}

async function selectGPUResource(value) {
  await evaluate(`(() => {
    const select = document.querySelector('.resource-search select[name="resourceName"]');
    select.value = ${JSON.stringify(value)};
    select.dispatchEvent(new Event("change", { bubbles: true }));
  })()`);
}

// Real browser presentation gate. The server supplies the same authenticated
// or explicitly synthetic snapshot as the rest of this test. Screenshots are
// optional artifacts of the actual running page, never fabricated previews.
async function verifyResourceAppearance() {
  const evidenceDir = process.env.CCP_BROWSER_EVIDENCE_DIR;
  if (evidenceDir) {
    await mkdir(evidenceDir, { recursive: true });
    // A text/contrast assertion alone does not detect missing CJK glyphs.
    // The screenshot runner installs Noto Sans CJK; check the actual font
    // used for the four Chinese characters in the GPU page heading.
    await evaluate("document.fonts.ready.then(() => true)");
    await send("DOM.enable");
    await send("CSS.enable");
    const { root } = await send("DOM.getDocument");
    const { nodeId } = await send("DOM.querySelector", { nodeId: root.nodeId, selector: "h1" });
    assert.ok(nodeId, "GPU heading exists for CJK font check");
    const { fonts } = await send("CSS.getPlatformFontsForNode", { nodeId });
    assert.ok(fonts.some(font => /Noto Sans CJK/.test(font.familyName) && font.glyphCount >= 4),
      "Chinese GPU heading must render using a CJK-capable system font");
    console.log("react_cjk_font=PASS rendered_heading=true");
    await send("CSS.disable");
    await send("DOM.disable");
  }
  async function theme(value) {
    await evaluate(`(() => { const select = document.querySelector('[aria-label="界面主题"]'); select.value = ${JSON.stringify(value)}; select.dispatchEvent(new Event('change', {bubbles:true})); })()`);
    await until(async () => await evaluate("document.querySelector('.app-shell').dataset.theme") === value, "theme " + value);
  }
  await theme("system");
  await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "dark" }] });
  assert.equal(await evaluate("getComputedStyle(document.querySelector('.app-shell')).colorScheme"), "dark");
  for (const appearance of ["light", "dark"]) {
    await theme(appearance);
    assert.equal(await evaluate("getComputedStyle(document.querySelector('.app-shell')).colorScheme"), appearance);
    const ratios = await evaluate(`(() => {
      const style = getComputedStyle(document.querySelector('.app-shell'));
      const color = n => style.getPropertyValue(n).trim();
      const lum = hex => {
        const rgb = [1,3,5].map(i => parseInt(hex.slice(i,i+2),16)/255)
          .map(v => v <= .04045 ? v/12.92 : ((v+.055)/1.055)**2.4);
        return .2126*rgb[0]+.7152*rgb[1]+.0722*rgb[2];
      };
      return [
        ["--text","--canvas",4.5], ["--text","--surface",4.5],
        ["--muted-text","--canvas",4.5], ["--muted-text","--surface",4.5],
        ["--muted-text","--surface-subtle",4.5], ["--accent","--accent-subtle",4.5],
        ["--accent-foreground","--accent",4.5], ["--accent","--surface",3],
        ["--success-text","--success-surface",4.5], ["--warning-text","--warning-surface",4.5],
        ["--danger-text","--danger-surface",4.5], ["--unknown-text","--unknown-surface",4.5],
        ["--control-border","--surface",3],
      ].map(([a,b,min]) => { const x=lum(color(a)), y=lum(color(b)); return {a,b,min,ratio:(Math.max(x,y)+.05)/(Math.min(x,y)+.05)}; });
    })()`);
    for (const {a,b,min,ratio} of ratios) assert.ok(ratio >= min, `contrast ${appearance} ${a}/${b}: ${ratio}`);
    // Check the actual rendered controls as well as the design tokens. In
    // particular, a theme switch must not momentarily paint a light control
    // with dark-theme foreground text.
    const controlRatios = await evaluate(`(() => {
      const luminance = color => {
        const rgb = color.match(/\\d+(?:\\.\\d+)?/g).slice(0, 3).map(v => Number(v)/255)
          .map(v => v <= .04045 ? v/12.92 : ((v+.055)/1.055)**2.4);
        return .2126*rgb[0]+.7152*rgb[1]+.0722*rgb[2];
      };
      return ['.resource-search input', '.nav-button.active', '.theme-control select'].map(selector => {
        const style = getComputedStyle(document.querySelector(selector));
        const a = luminance(style.color), b = luminance(style.backgroundColor);
        return { selector, ratio: (Math.max(a,b)+.05)/(Math.min(a,b)+.05) };
      });
    })()`);
    for (const {selector,ratio} of controlRatios) assert.ok(ratio >= 4.5, `rendered control contrast ${appearance} ${selector}: ${ratio}`);
    for (const width of [1440, 1280, 1024, 768, 390, 320]) {
      await send("Emulation.setDeviceMetricsOverride", { width, height: 900, deviceScaleFactor: 1, mobile: false });
      const layout = await evaluate(`(() => {
        const region = document.querySelector('[aria-label="GPU 资源上报表格"]');
        return { viewport: innerWidth, document: document.documentElement.scrollWidth, region: region.clientWidth, scroll: region.scrollWidth };
      })()`);
      assert.equal(layout.viewport, width);
      assert.ok(layout.document <= width + 1, `page horizontal overflow at ${width}px (${appearance})`);
      if (width <= 390) assert.ok(layout.scroll > layout.region, "wide table scrolls inside its labelled region");
      if (evidenceDir && (width === 1440 || width === 390)) {
        await evaluate("window.scrollTo(0,0)");
        const shot = await send("Page.captureScreenshot", { format: "png", captureBeyondViewport: false });
        assert.ok(shot.data);
        await writeFile(join(evidenceDir, `${mode}-${appearance}-gpus-${width}.png`), Buffer.from(shot.data, "base64"));
      }
    }
  }
  await send("Emulation.clearDeviceMetricsOverride");
  await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-reduced-motion", value: "reduce" }] });
  assert.equal(await evaluate("getComputedStyle(document.querySelector('.nav-button')).transitionDuration.split(',').every(value => value.trim() === '0s')"), true);
  await send("Emulation.setEmulatedMedia", { features: [] });
  await theme("system");
  await evaluate(`document.querySelector('[aria-label="界面主题"]').focus()`);
  await send("Input.dispatchKeyEvent",{type:"keyDown",key:"Tab",code:"Tab",windowsVirtualKeyCode:9});
  await send("Input.dispatchKeyEvent",{type:"keyUp",key:"Tab",code:"Tab",windowsVirtualKeyCode:9});
  assert.equal(await evaluate("document.activeElement?.getAttribute('aria-label') === '界面主题'"), false, "keyboard focus advanced");
  console.log(`react_resource_appearance=PASS mode=${mode} widths=1440,1280,1024,768,390,320 themes=light,dark,system contrast=verified real_browser=true physical_gpu=false`);
}

// Keep the actual read-only router aligned with the disabled Workloads page.
// These are deliberate test-only reads, after checking no implicit UI request.
async function assertUnmountedWorkloadReads(status) {
  for (const path of ["/api/v1/workloads", "/api/v1/workloads/fixture-workload"]) {
    assert.equal(await status(path), 404, "unmounted Workload read: " + path);
  }
}

try {
  await browser.navigate(origin + "/");
  if (mode === "demo") {
    await contains("Demo 数据已加载");
    assert.equal(await evaluate("document.body.dataset.mode"), "demo");
    await absent("管理员登录");
    await click("查看集群");
    await contains("demo-cpu-01");
    await click("Dashboard");
    await click("查看 GPU 资源上报");
    await contains("huawei.com/Ascend910");
    await contains("Node.status 资源上报，不是设备清单");
    await click("Dashboard");
    await click("Setup");
    await contains("DEMO_ONLY");
    await contains("不代表集群已接入");
    await contains("ccp-console -check-config");
    await contains("-check-node-source");
    await contains("任一预检非零退出时停止启动");
    await click("Workloads");
    await contains("DEMO_UNSUPPORTED");
    assert.equal(await evaluate("[...document.querySelectorAll('.workload-actions button')].length === 2 && [...document.querySelectorAll('.workload-actions button')].every(b => b.disabled)"), true);
    assert.equal(await evaluate("performance.getEntriesByType('resource').some(e => new URL(e.name).pathname.startsWith('/api/v1/workloads'))"), false);
    await assertUnmountedWorkloadReads(status);
    await click("Clusters");
    await contains("demo-cpu-01");
    await absent("读取主机资产");
    await absent("主机资产证据");
    assert.equal(await evaluate("performance.getEntriesByType('resource').some(e => new URL(e.name).pathname === '/api/v1/console/host-inventory')"), false);
    assert.equal(await status("/api/v1/console/host-inventory"), 404);
    console.log("react_host_inventory_demo_boundary=PASS route=404 ui=absent implicit_reads=0 physical_gpu=false");
    assert.equal((await rows()).length, 3);
    await searchResources(" DEMO-CPU-01 ");
    await until(async () => (await rows()).length === 1, "filtered node row");
    await searchResources("no-such-node");
    await contains("没有匹配的资源，请调整搜索或筛选条件。");
    assert.equal((await rows()).length, 0);
    await click("清除搜索");
    await until(async () => (await rows()).length === 3, "reset node rows");
    const ascending = await rows();
    await evaluate("(() => { const select = document.querySelectorAll('.resource-list-controls select')[1]; select.value = 'desc'; select.dispatchEvent(new Event('change', { bubbles: true })); })()");
    await until(async () => JSON.stringify(await rows()) === JSON.stringify([...ascending].reverse()), "descending node rows");
    await click("重置筛选");
    await until(async () => JSON.stringify(await rows()) === JSON.stringify(ascending), "reset node sort");
    await click("GPUs");
    await contains("huawei.com/Ascend910");
    const reports = await rows();
    assert.deepEqual(reports.map(row => [row[1], row[2], row[3]]).sort(), [
      ["huawei.com/Ascend910", "8", "6"], ["nvidia.com/gpu", "4", "4"],
    ]);
    assert.ok(reports.every(row => row[5].includes("物理设备状态：未验证")));
    await verifyResourceAppearance();
    await absent("读取 GPU 引用");
    assert.equal(await evaluate("performance.getEntriesByType('resource').some(e => new URL(e.name).pathname === '/api/v1/gpu-references')"), false);
    await selectGPUResource("huawei.com/Ascend910");
    await until(async () => (await rows()).length === 1, "exact GPU resource facet");
    assert.deepEqual((await rows())[0].slice(1, 4), ["huawei.com/Ascend910", "8", "6"]);
    await click("重置筛选");
    await until(async () => (await rows()).length === 2, "reset GPU facets");
    assert.equal(await status("/api/v1/console/session"), 404);
    assert.equal(await status("/live.html"), 404);
    assert.equal(await status("/api/v1/observations?project_id=other"), 400);
    console.log(embedded ? "react_embedded_demo=PASS source=synthetic physical_gpu=false" : "react_go_demo=PASS source=synthetic handler=actual physical_gpu=false");
  } else {
    await contains("管理员登录");
    assert.equal(await evaluate("document.body.dataset.mode"), "live");
    await absent("browser-react-node");
    assert.equal(await status("/api/v1/observations"), 401);
    assert.equal(await status("/index.html"), 404);
    await absent("读取主机资产");
    await absent("主机资产证据");
    await fillLogin("admin", "incorrect-fixture-password");
    await contains("登录失败");
    await absent("browser-react-node");
    await fillLogin("admin", "browser-fixture-password");
    await contains("Live 会话与项目范围已验证");

    // The actual Go session must be Secure, HttpOnly and SameSite=Strict.
    const cookies = (await send("Network.getAllCookies")).cookies;
    const session = cookies.find(cookie => cookie.name === "__Host-ccp_session");
    assert.ok(session && session.httpOnly && session.secure && session.sameSite === "Strict");
    assert.equal(await evaluate("document.cookie"), "");
    assert.equal(await evaluate("localStorage.length + sessionStorage.length"), 0);
    await click("查看节点");
    await contains("browser-react-node");
    // Default Go Live deployment does not opt into the Host Inventory route.
    // The real session must not publish scope, and even an explicit click must
    // not access the disabled evidence endpoint. Check network before the
    // deliberate test-only direct route probe.
    await contains("尚未读取本次观察的主机资产");
    assert.equal(await evaluate("fetch('/api/v1/console/session', {cache:'no-store'}).then(r => r.json()).then(s => Object.hasOwn(s, 'host_inventory_scope'))"), false);
    assert.equal(await evaluate("performance.getEntriesByType('resource').some(e => new URL(e.name).pathname === '/api/v1/console/host-inventory')"), false);
    await click("读取主机资产");
    await contains("主机资产未启用");
    await absent("当前授权证据记录：");
    assert.equal(await evaluate("performance.getEntriesByType('resource').some(e => new URL(e.name).pathname === '/api/v1/console/host-inventory')"), false);
    assert.equal(await status("/api/v1/console/host-inventory"), 404);
    await click("Dashboard");
    await absent("主机资产未启用");
    console.log("react_host_inventory_default_live_boundary=PASS auth=actual route=404 scope=absent explicit_read=blocked physical_gpu=false");
    await click("查看 GPU 资源上报");
    await contains("nvidia.com/gpu");
    assert.ok((await rows()).some(row => row[1] === "nvidia.com/gpu" && row[2] === "0" && row[3] === "0"));
    await click("Dashboard");
    await click("Setup");
    await contains("NODE_OBSERVATIONS_READ");
    await contains("安装状态与 RBAC 完整权限未验证");
    await contains("ccp-console -check-config");
    await contains("-check-node-source");
    await contains("预检成功不代表物理 GPU 就绪");
    await click("Workloads");
    await contains("API_UNAVAILABLE");
    assert.equal(await evaluate("[...document.querySelectorAll('.workload-actions button')].length === 2 && [...document.querySelectorAll('.workload-actions button')].every(b => b.disabled)"), true);
    assert.equal(await evaluate("performance.getEntriesByType('resource').some(e => new URL(e.name).pathname.startsWith('/api/v1/workloads'))"), false);
    await assertUnmountedWorkloadReads(status);
    await click("Clusters");
    await contains("browser-react-node");
    await contains("project-a");
    await evaluate("document.querySelector('tbody .node-evidence summary').click()");
    await contains("来源：kubernetes/core/v1/node.status");
    await contains("主机与物理设备身份：未取得独立证据");
    await contains("同项目、集群、来源及 Node UID 的 GPU 上报：2 条");
    await contains("Capacity：0 · Allocatable：0");
    await click("GPUs");
    assert.equal(await evaluate("document.querySelector('tbody .node-evidence')"), null);
    await contains("huawei.com/Ascend910");
    const reports = await rows();
    assert.deepEqual(reports.map(row => [row[1], row[2], row[3]]).sort(), [
      ["huawei.com/Ascend910", "4", "3"], ["nvidia.com/gpu", "0", "0"],
    ]);
    assert.ok(reports.every(row => row[5].includes("物理设备状态：未验证")));
    await verifyResourceAppearance();
    await contains("尚未读取本次快照的引用");
    assert.equal(await evaluate("performance.getEntriesByType('resource').some(e => new URL(e.name).pathname === '/api/v1/gpu-references')"), false);
    await click("读取 GPU 引用");
    await contains("未启用或入口不可用");
    await absent("同资源插件引用：");
    await searchResources(" NVIDIA.COM/GPU ");
    await until(async () => (await rows()).length === 1, "filtered GPU row");
    assert.deepEqual((await rows())[0].slice(1, 4), ["nvidia.com/gpu", "0", "0"]);
    await click("清除搜索");
    await until(async () => (await rows()).length === 2, "reset GPU rows");
    await searchResources("browser-react-node");
    await selectGPUResource("nvidia.com/gpu");
    await until(async () => (await rows()).length === 1, "combined Live search and exact GPU facet");
    assert.deepEqual((await rows())[0].slice(1, 4), ["nvidia.com/gpu", "0", "0"]);
    assert.equal(await status("/api/v1/console/logout", { method: "POST" }), 403);
    assert.equal(await status("/api/v1/console/session"), 200);

    // Upstream inventory denial is a 502 source failure, not an empty snapshot.
    await click("刷新观察");
    await contains("当前数据不可用");
    await contains("诊断代码：HTTP_ERROR");
    await absent("browser-react-node");
    await absent("project-a");
    assert.equal(await evaluate("document.querySelector('.resource-search input')"), null);
    assert.equal(await evaluate("document.querySelector('.resource-search select[name=resourceName]')"), null);
    await click("重新验证");
    await contains("browser-react-node");
    assert.equal(await evaluate("document.querySelector('.resource-search input').value"), "");
    assert.equal(await evaluate("document.querySelector('.resource-search select[name=resourceName]').value"), "");
    await contains("尚未读取本次快照的引用");
    await absent("未启用或入口不可用");
    await click("退出登录");
    await contains("管理员登录");
    // The rendered login panel appears before revocation finishes: poll the
    // actual server status instead of mistaking local withdrawal for logout.
    await until(async () => (await status("/api/v1/console/session")) === 401, "server-side logout");
    assert.equal(await status("/api/v1/observations"), 401);
    await absent("project-a");
    await absent("browser-react-node");

    if (!embedded) {
      await fillLogin("admin", "browser-fixture-password");
      await contains("Live 会话与项目范围已验证");
      await contains("browser-react-node");
      // The upstream fixture advances the server clock during this read; a
      // failed/stale inventory response must not leave the previous facts visible.
      await click("刷新观察");
      await contains("当前数据不可用");
      await absent("browser-react-node");
      await click("重新验证");
      await contains("管理员登录");
      assert.equal(await status("/api/v1/console/session"), 401);
      await absent("project-a");
      await absent("browser-react-node");
      console.log("react_go_live=PASS handler=actual auth=actual inventory=https-fixture expiry=verified physical_gpu=false");
    } else {
      console.log("react_embedded_live=PASS auth=actual inventory=https-fixture logout=401 physical_gpu=false");
    }
  }
  for (const width of [320, 390, 768, 1440]) {
    await send("Emulation.setDeviceMetricsOverride", { width, height: 800, deviceScaleFactor: 1, mobile: false });
    await until(() => evaluate(`innerWidth === ${width}`), "viewport " + width);
    assert.equal(await evaluate("document.documentElement.scrollWidth <= innerWidth"), true, "layout " + width);
  }
  assert.deepEqual(exceptions, [], "uncaught browser exceptions");
} finally {
  await browser.close();
}
