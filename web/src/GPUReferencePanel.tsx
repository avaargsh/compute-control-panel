import { useLayoutEffect, useState } from "react";
import { ConsoleAPIError, fetchGPUReferences, type LiveSnapshotResult } from "./api";
import { createReferenceReadGate } from "./reference-read-gate";

type Result = Awaited<ReturnType<typeof fetchGPUReferences>>;
const labels: Record<Result["state"], string> = {
  NOT_ENABLED: "未启用或入口不可用",
  UNKNOWN: "证据未知",
  STALE: "证据过期",
  CONFLICT: "证据冲突",
  MATCHED_REFERENCES: "引用已匹配",
};

export function GPUReferencePanel({ session, onAuthorityFailure }: {
  session: LiveSnapshotResult["session"];
  onAuthorityFailure: (error: ConsoleAPIError) => void;
}) {
  const [gate] = useState(createReferenceReadGate);
  const [pending, setPending] = useState(false);
  const [result, setResult] = useState<Result>();
  const [error, setError] = useState<string>();
  useLayoutEffect(() => () => gate.cancel(), [gate]);

  async function read() {
    const active = gate.begin();
    if (!active) return;
    setPending(true);
    setResult(undefined);
    setError(undefined);
    try {
      const next = await fetchGPUReferences(session, (input, options) => {
        active.signal.throwIfAborted();
        return fetch(input, {
          ...options,
          signal: options?.signal ? AbortSignal.any([active.signal, options.signal]) : active.signal,
        });
      });
      if (!gate.finish(active)) return;
      setResult(next);
      setPending(false);
    } catch (cause) {
      if (!gate.finish(active)) return;
      setPending(false);
      const failure = cause instanceof ConsoleAPIError ? cause : new ConsoleAPIError("GPU_REFERENCE_INVALID");
      setError(failure.code);
      if (failure.status === 401 || failure.status === 403 ||
          failure.code === "SESSION_CHANGED" || failure.code === "SESSION_UNVERIFIED" ||
          failure.code === "SESSION_FINGERPRINT_UNAVAILABLE") {
        onAuthorityFailure(failure);
      }
    }
  }

  return (
    <section className="panel" aria-labelledby="gpu-reference-heading">
      <div className="panel-heading">
        <div>
          <h2 id="gpu-reference-heading">本机 GPU 引用摘要（可选）</h2>
          <p>独立只读来源；仅限部署管理员绑定的 Node、命名空间及资源类型，与列表筛选无关。</p>
        </div>
        <button className="secondary-button" type="button" onClick={() => void read()} disabled={pending}>
          读取 GPU 引用
        </button>
      </div>
      <div className="workload-access">
        <div className="notice" aria-live="polite">
          <strong>{pending ? "正在验证引用证据…" : error ? "引用读取失败" : result ? labels[result.state] : "尚未读取本次快照的引用"}</strong>
          {error && <p className="mono">诊断代码：{error}</p>}
          {result?.state === "MATCHED_REFERENCES" && (
            <>
              <p>同资源插件引用：{result.counts.same_resource_plugin_references}</p>
              <p>命名空间 Claim 引用：{result.counts.namespace_claim_references}</p>
            </>
          )}
          <p>引用记录不等同于物理设备数量，不能用于推导空闲、健康、分配或释放。未验证的证据不显示计数。</p>
        </div>
        <p className="muted">仅展示本次主动读取结果；刷新观察、离开页面或会话失效时清除。</p>
      </div>
    </section>
  );
}
