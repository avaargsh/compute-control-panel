import { useLayoutEffect, useState } from "react";
import { ConsoleAPIError, fetchHostInventory, type LiveSnapshotResult } from "./api";
import { HostInventoryPanel } from "./HostInventoryPanel";
import { deriveHostInventoryView } from "./host-inventory-view";
import type { HostInventorySession } from "./host-inventory-session";
import type { HostInventory } from "./host-inventory";
import { createReferenceReadGate } from "./reference-read-gate";
import { createHostInventoryExpiry, type HostInventoryClock } from "./host-inventory-expiry";

type Evidence = { session: HostInventorySession; payload: HostInventory; lease: ReturnType<typeof createHostInventoryExpiry> };
const clock = (): HostInventoryClock => ({ wallMs: Date.now(), monotonicMs: performance.now() });
// Re-read visibility after an await; do not narrow the mutable DOM property across it.
const pageHidden = (): boolean => document.visibilityState === "hidden";

// Mounted only under a currently verified Live snapshot. The parent keys the
// reader to the observation epoch, and unmounts it on navigation, revalidation,
// logout and page suspension. Evidence is never stored in the query cache.
export function HostInventoryReader({ session, onAuthorityFailure }: {
  session: LiveSnapshotResult["session"];
  onAuthorityFailure: (error: ConsoleAPIError) => void;
}) {
  const [gate] = useState(createReferenceReadGate);
  const [pending, setPending] = useState(false);
  const [evidence, setEvidence] = useState<Evidence>();
  const [status, setStatus] = useState<"IDLE" | "NOT_ENABLED" | "EXPIRED">("IDLE");
  const [error, setError] = useState<string>();

  useLayoutEffect(() => {
    function withdraw() {
      gate.cancel();
      setEvidence(undefined);
      setPending(false);
      setStatus("EXPIRED");
    }
    function visibility() {
      if (pageHidden()) withdraw();
    }
    window.addEventListener("pagehide", withdraw);
    document.addEventListener("visibilitychange", visibility);
    return () => {
      gate.cancel();
      window.removeEventListener("pagehide", withdraw);
      document.removeEventListener("visibilitychange", visibility);
    };
  }, [gate, session.project_id, session.marker]);

  useLayoutEffect(() => {
    if (!evidence) return;
    let timer: number | undefined;
    const tick = () => {
      const remaining = evidence.lease.remaining(clock());
      if (remaining <= 0 || pageHidden() ||
          evidence.session.project_id !== session.project_id || evidence.session.marker !== session.marker) {
        evidence.lease.withdraw();
        setEvidence(undefined);
        setStatus("EXPIRED");
        return;
      }
      timer = window.setTimeout(tick, Math.min(remaining, 250));
    };
    tick();
    return () => {
      if (timer !== undefined) window.clearTimeout(timer);
      evidence.lease.withdraw();
    };
  }, [evidence, session.project_id, session.marker]);

  async function read() {
    if (pageHidden()) return;
    const started = clock();
    const active = gate.begin();
    if (!active) return;
    setPending(true);
    setEvidence(undefined);
    setStatus("IDLE");
    setError(undefined);
    try {
      const result = await fetchHostInventory(session, fetch, active.signal);
      if (!gate.finish(active)) return;
      setPending(false);
      if (result.state === "NOT_ENABLED") {
        setStatus("NOT_ENABLED");
        return;
      }
      const view = deriveHostInventoryView({
        session: result.session,
        evidence: { session: result.session, payload: result.payload },
        now: new Date().toISOString(),
      });
      if (view.state !== "VERIFIED" || result.session.marker !== session.marker ||
          result.session.project_id !== session.project_id) {
        setError("HOST_INVENTORY_INVALID");
        return;
      }
      const lease = createHostInventoryExpiry(view.evidence.expires_at, started);
      if (lease.remaining(clock()) <= 0 || pageHidden()) {
        lease.withdraw();
        setStatus("EXPIRED");
        return;
      }
      setEvidence({ session: result.session, payload: view.evidence, lease });
    } catch (cause) {
      if (!gate.finish(active)) return;
      setPending(false);
      const failure = cause instanceof ConsoleAPIError ? cause : new ConsoleAPIError("HOST_INVENTORY_INVALID");
      setError(failure.code);
      if (failure.status === 401 || failure.status === 403 ||
          failure.code === "SESSION_CHANGED" || failure.code === "SESSION_UNVERIFIED" ||
          failure.code === "SESSION_FINGERPRINT_UNAVAILABLE" ||
          failure.code === "HOST_INVENTORY_SCOPE_UNVERIFIED") {
        onAuthorityFailure(failure);
      }
    }
  }

  const current = evidence && evidence.session.project_id === session.project_id &&
    evidence.session.marker === session.marker ? evidence : undefined;
  return (
    <>
      <section className="panel" aria-label="主机资产读取">
        <div className="panel-heading">
          <div>
            <h2>Host Inventory</h2>
            <p>按服务端授权范围主动读取，不使用列表筛选决定权限。</p>
          </div>
          <button className="secondary-button" type="button" onClick={() => void read()} disabled={pending}>
            读取主机资产
          </button>
        </div>
        <div className="workload-access" aria-live="polite">
          {pending ? "正在验证主机资产…" : error ? <p role="alert">诊断代码：{error}</p> :
            status === "NOT_ENABLED" ? "主机资产未启用" :
            status === "EXPIRED" ? "主机资产证据已撤回，请重新读取" :
            !evidence ? "尚未读取本次观察的主机资产" : null}
          <p className="muted">刷新、离开页面、会话失效或证据到期后清除，不自动恢复旧证据。</p>
        </div>
      </section>
      <HostInventoryPanel session={current?.session} evidence={current} now={new Date().toISOString()} />
    </>
  );
}
