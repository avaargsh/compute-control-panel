// Actual Chromium + Go auth/router + grant file reader + mTLS. The publisher,
// inventory observations and upstream service response are controlled fixtures.
import assert from "node:assert/strict";
import { launchChromium, until } from "./chromium.mjs";

const [chrome, origin, pin] = process.argv.slice(2);
assert.match(origin, /^https:\/\/127\.0\.0\.1:\d+$/);
const browser = await launchChromium(chrome, pin);
const { evaluate, contains, absent, click, fillLogin, exceptions } = browser;
const path = "/api/v1/console/host-inventory";
const status = (url, options = {}) => evaluate(`fetch(${JSON.stringify(url)}, ${JSON.stringify(options)}).then(r => r.status)`);
const host = "browser-private-host";
const read = () => click("读取主机资产");

try {
  await browser.navigate(origin + "/");
  await contains("管理员登录");
  await absent("读取主机资产");
  assert.equal(await status(path), 401);
  await fillLogin("admin", "this-is-a-long-test-password");
  await contains("Live 会话与项目范围已验证");
  await click("Clusters");
  await contains("browser-host-node");
  await contains("尚未读取本次观察的主机资产");
  await absent(host);
  assert.equal(await status(path + "?pool=other"), 400);
  assert.equal(await status(path, { method: "POST" }), 405);

  await read();
  await contains(host);
  await contains("当前授权证据记录：1");
  await contains("browser-private-node-uid");
  await evaluate("document.querySelector('[aria-labelledby] table details summary').click()");
  await contains("browser-private-lease");
  await absent("private-browser-grant");
  await contains("主机资产证据已撤回，请重新读取");
  await absent(host);
  await absent("browser-private-lease");

  await read();
  await contains("当前授权证据记录：0");
  await contains("当前授权范围没有主机路由证据，不代表不存在主机。");
  await absent(host);

  // The third service request removes the grant before returning evidence.
  // The actual Go publication bracket must reject it; no host may reappear.
  await read();
  await contains("尚未读取本次观察的主机资产");
  await absent(host);
  await absent("当前授权证据记录：");
  assert.equal(await status(path), 403);

  await click("退出登录");
  await contains("管理员登录");
  await until(async () => (await status("/api/v1/console/session")) === 401, "server-side logout");
  assert.equal(await status(path), 401);
  await absent(host);
  await absent("读取主机资产");
  assert.deepEqual(exceptions, []);
  console.log("react_host_inventory_browser=PASS auth=actual grant_file=fixture mtls=actual service=fixture positive=verified empty=verified expiry=verified revocation=verified logout=401 physical_gpu=false");
} finally {
  await browser.close();
}
