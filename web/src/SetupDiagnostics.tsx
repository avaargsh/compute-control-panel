import { deriveSetupDiagnostics } from "./setup-diagnostics";
import type { ObservationSnapshot } from "./observation";
import type { ConsoleMode } from "./console-mode";

export function SetupDiagnostics({ mode, snapshot, sessionVerified }: { mode: ConsoleMode; snapshot: ObservationSnapshot; sessionVerified: boolean }) {
  const evidence = deriveSetupDiagnostics(mode, sessionVerified, snapshot.items);
  return (
    <section className="panel" aria-labelledby="setup-title">
      <div className="panel-heading">
        <div>
          <h2 id="setup-title">接入证据与配置检查</h2>
          <p>只读检查清单；不执行安装、注册或权限变更。</p>
        </div>
        <span className="record-count">{evidence.state}</span>
      </div>
      <div className="snapshot-facts">
        <div><span>Node 观察记录</span><strong>{evidence.nodeCount ?? "未验证"}</strong></div>
        <div><span>Node 记录中的集群标识</span><strong>{evidence.clusterCount ?? "未验证"}</strong></div>
        <div><span>集群注册与完整 RBAC</span><strong>未验证</strong></div>
      </div>
      <div className="setup-checklist">
        <div className="notice">
          <strong>{mode === "demo" ? "不代表集群已接入" : "安装状态与 RBAC 完整权限未验证"}</strong>
          <p>{evidence.state === "NO_NODE_OBSERVATIONS" ? "当前已授权快照无 Node 记录；不代表不存在集群。" : "观察记录不等于集群注册、节点健康、安装成功或完整权限验证。"}</p>
        </div>
        <h3>部署侧检查步骤（尚未由浏览器执行）</h3>
        <ol>
          <li>使用已验证的安装候选及独立校验值，核对目标版本。</li>
          <li>在部署主机运行 <code>ccp-console -check-config</code>，携带已配置的启动参数。此离线检查不访问 Kubernetes。</li>
          <li>使用专用 Node 只读 ServiceAccount、受信任 CA 和 HTTPS；由部署管理员核对 RBAC 与 token 轮换。</li>
          <li>离线检查成功后，将 <code>-check-config</code> 替换为 <code>-check-node-source</code>，保留相同的已验证启动参数。在线预检通过 TLS 和专用凭据读取 Node 观察，不监听 Console 端口；两个预检参数不能同时使用。</li>
          <li>任一预检非零退出时停止启动，按诊断代码排查；两项成功后移除预检参数，启动 Live Console 并登录刷新观察，确认当前授权范围和数据来源。预检成功不代表物理 GPU 就绪。</li>
        </ol>
        <p className="muted">不在浏览器填写或保存 kubeconfig、证书、token 或管理员密钥；未提供集群写入接口。</p>
      </div>
    </section>
  );
}
