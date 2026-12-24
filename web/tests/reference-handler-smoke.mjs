// Real Go session/router and built UI; reference and inventory sources are fixtures.
import assert from "node:assert/strict";
import { launchChromium, until } from "./chromium.mjs";

const [chrome, origin, pin] = process.argv.slice(2);
assert.match(origin, /^https:\/\/127\.0\.0\.1:\d+$/);
const browser = await launchChromium(chrome, pin);
const { evaluate, contains, absent, click, fillLogin, exceptions } = browser;
const path = "/api/v1/gpu-references";
const status = (url, options = {}) => evaluate(`fetch(${JSON.stringify(url)}, ${JSON.stringify(options)}).then(r => r.status)`);
const matched = "命名空间 Claim 引用：17";
const read = () => click("读取 GPU 引用");
const login = async () => {
  await contains("管理员登录");
  await fillLogin("admin", "browser-fixture-password");
  await contains("Live 会话与项目范围已验证");
  await click("GPUs");
  await contains("尚未读取本次快照的引用");
};
try {
  await browser.navigate(origin + "/");
  await contains("管理员登录");
  assert.equal(await status(path), 401);
  await login();
  assert.equal(await status(path + "?project=other"), 400);
  assert.equal(await status(path, { method: "POST" }), 405);
  await read();
  await contains("引用已匹配");
  await contains(matched);
  await contains("同资源插件引用：0");
  await read();
  await contains("引用读取失败");
  await contains("诊断代码：HTTP_ERROR");
  await absent(matched);
  await absent("同资源插件引用：0");
  await read();
  await contains(matched);
  await click("Clusters");
  await absent(matched);
  await click("GPUs");
  await contains("尚未读取本次快照的引用");
  await click("刷新观察");
  await contains("尚未读取本次快照的引用");
  await absent(matched);
  await click("退出登录");
  await contains("管理员登录");
  // Poll the session, not the stateful reference fixture: a request racing
  // logout could otherwise consume the fourth (expiry-triggering) source read.
  await until(async () => (await status("/api/v1/console/session")) === 401, "server-side session revocation");
  assert.equal(await status(path), 401);
  await login();
  // The fourth source read crosses the actual server-side session deadline.
  await read();
  await contains("管理员登录");
  await absent(matched);
  await absent("browser-react-node");
  assert.equal(await status(path), 401);
  assert.deepEqual(exceptions, []);
  console.log("react_gpu_reference_browser=PASS auth=actual reference=fixture positive=verified denial=verified expiry=verified logout=401 physical_gpu=false");
} finally {
  await browser.close();
}
