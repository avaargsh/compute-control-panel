import { useId } from "react";
import { deriveHostInventoryView, type HostInventoryViewInput } from "./host-inventory-view";

// Unmounted presentation component. The caller must independently authorize
// the source, maintain the current session and time, and withdraw on refresh,
// revocation, navigation or pagehide. This component performs no reads.
export function HostInventoryPanel(props: HostInventoryViewInput) {
  const heading = useId();
  const view = deriveHostInventoryView(props);
  return (
    <section className="panel" aria-labelledby={heading}>
      <div className="panel-heading">
        <div>
          <h2 id={heading}>主机资产证据</h2>
          <p>仅展示当前项目获准读取的主机活性证据。</p>
        </div>
      </div>
      {view.state === "NOT_VERIFIED" ? (
        <p role="status">主机资产证据未验证或已失效</p>
      ) : (
        <>
          <p role="status">当前授权证据记录：{view.evidence.items.length}</p>
          <p>证据有效期：<time dateTime={view.evidence.expires_at}>{view.evidence.expires_at}</time></p>
          {view.evidence.items.length === 0 ? (
            <p>当前授权范围没有主机路由证据，不代表不存在主机。</p>
          ) : (
            <div className="table-scroll">
              <table>
                <thead>
                  <tr><th scope="col">Host ID</th><th scope="col">Provider / Cluster</th><th scope="col">Node UID</th><th scope="col">观察证据</th></tr>
                </thead>
                <tbody>
                  {view.evidence.items.map(item => (
                    <tr key={item.host_id}>
                      <td className="mono">{item.host_id}</td>
                      <td><div>{item.provider_id}</div><div>{item.cluster_scope}</div></td>
                      <td className="mono">{item.node_uid}</td>
                      <td>
                        <details>
                          <summary>查看主机证据</summary>
                          <dl>
                            <dt>Node ResourceVersion</dt><dd>{item.node_resource_version}</dd>
                            <dt>Lease UID</dt><dd>{item.lease_uid}</dd>
                            <dt>Lease ResourceVersion</dt><dd>{item.lease_resource_version}</dd>
                            <dt>Last Recorded At</dt><dd><time dateTime={item.last_recorded_at}>{item.last_recorded_at}</time></dd>
                            <dt>Observed At</dt><dd><time dateTime={item.observed_at}>{item.observed_at}</time></dd>
                            <dt>Expires At</dt><dd><time dateTime={item.expires_at}>{item.expires_at}</time></dd>
                          </dl>
                        </details>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </>
      )}
      <p className="muted">主机活性证据不代表物理 GPU 身份、健康、空闲容量或可调度性。</p>
    </section>
  );
}
