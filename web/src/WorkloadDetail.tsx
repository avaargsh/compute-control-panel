import type { projectWorkloadDetail } from "./workload-detail";

type Detail = ReturnType<typeof projectWorkloadDetail>;

// Presentation only: the caller must obtain and validate an authorized detail.
// No network requests, mutation controls, or synthetic records.
export function WorkloadDetail({ detail }: { detail: Detail }) {
  const { workload, allocations, operations, latestAllocationEvidence, executionEvidence } = detail;
  const latestText = latestAllocationEvidence === "PRESENT" ? detail.latestAllocation?.allocation_id
    : latestAllocationEvidence === "NOT_REFERENCED" ? "未提供关联，不代表已释放"
      : latestAllocationEvidence === "HISTORY_TRUNCATED" ? "历史截断，关联未验证" : "关联未验证";
  return (
    <>
      <section className="panel" aria-label="Workload 持久化状态">
        <div className="panel-heading"><div><h2>Workload Detail</h2><p>控制面记录，不代表实际执行状态</p></div></div>
        <div className="snapshot-facts">
          <div><span>Workload ID</span><strong className="mono">{workload.workload_id}</strong></div>
          <div><span>Project</span><strong className="mono">{workload.project_id}</strong></div>
          <div><span>Desired State</span><strong>{workload.desired_state}</strong></div>
          <div><span>Observed Phase</span><strong>{workload.observed_phase}</strong></div>
          <div><span>Generation / Version</span><strong>{workload.desired_generation} / {workload.version}</strong></div>
          <div><span>最新 Allocation</span><strong className="mono">{latestText}</strong></div>
          <div><span>Created At</span><strong className="mono">{workload.created_at}</strong></div>
          <div><span>Updated At</span><strong className="mono">{workload.updated_at}</strong></div>
        </div>
      </section>
      {detail.history_truncated && <div className="notice" role="status"><strong>历史记录已截断</strong><p>只展示响应中的记录，不能据此判断旧操作不存在。</p></div>}
      <section className="panel" aria-label="Allocation History">
        <div className="panel-heading"><h2>Allocation History</h2></div>
        {allocations.length === 0 ? <div className="empty-state">{detail.history_truncated ? "当前响应未包含 Allocation 历史" : "当前响应无 Allocation 记录"}</div> :
          <div className="table-scroll"><table><thead><tr><th>ID</th><th>Provider / Pool</th><th>Generation / Version</th><th>Phase</th></tr></thead><tbody>
            {allocations.map(row => <tr key={row.allocation_id}><td className="mono">{row.allocation_id}</td><td className="mono">{row.provider_id} / {row.pool_id}</td><td>{row.desired_generation} / {row.version}</td><td>{row.phase}</td></tr>)}
          </tbody></table></div>}
      </section>
      <section className="panel" aria-label="Operation History">
        <div className="panel-heading"><h2>Operation History</h2></div>
        {operations.length === 0 ? <div className="empty-state">{detail.history_truncated ? "当前响应未包含 Operation 历史" : "当前响应无 Operation 记录"}</div> :
          <div className="table-scroll"><table><thead><tr><th>ID</th><th>Provider / Allocation</th><th>Kind</th><th>Generation / Version</th><th>Status</th><th>后续处理</th></tr></thead><tbody>
            {operations.map(row => <tr key={row.compute_operation_id}><td className="mono">{row.compute_operation_id}</td><td className="mono">{row.provider_id} / {row.allocation_id ?? "未提供"}</td><td>{row.operation_kind}</td><td>{row.desired_generation} / {row.version}</td><td>{row.status}</td><td>{row.cleanup_required ? "需要清理" : "未标记清理"}；{row.reconcile_required ? "需要协调" : "未标记协调"}</td></tr>)}
          </tbody></table></div>}
      </section>
      <section className="panel" aria-label="独立执行证据">
        <div className="panel-heading"><div><h2>独立执行证据</h2><p>当前详情契约未提供外部观察或有效期，不能推断新鲜度或物理状态。</p></div></div>
        <div className="snapshot-facts">
          <div><span>Kueue Queued</span><strong>{executionEvidence.queued}</strong></div>
          <div><span>Kueue Admitted</span><strong>{executionEvidence.admitted}</strong></div>
          <div><span>Pod Placed</span><strong>{executionEvidence.placed}</strong></div>
          <div><span>Device Assigned</span><strong>{executionEvidence.deviceAssigned}</strong></div>
          <div><span>Running</span><strong>{executionEvidence.running}</strong></div>
          <div><span>Resource Released</span><strong>{executionEvidence.release}</strong></div>
        </div>
      </section>
    </>
  );
}
