import { useLayoutEffect, useState } from "react";
import { ConsoleAPIError, fetchHostInventory, type LiveSnapshotResult } from "./api";
import { HostInventoryPanel } from "./HostInventoryPanel";
import { hostInventoryDisplayDelay } from "./host-inventory-lifetime";
import { createReferenceReadGate } from "./reference-read-gate";
import type { HostInventoryViewInput } from "./host-inventory-view";

export function LiveHostInventoryPanel({ session, onAuthorityFailure }: {
  session: LiveSnapshotResult["session"];
  onAuthorityFailure: (error: ConsoleAPIError) => void;
}) {
  const [gate] = useState(createReferenceReadGate);
  const [pending, setPending] = useState(false);
  const [view, setView] = useState<HostInventoryViewInput>();
  const [status, setStatus] = useState("尚未读取主机证据");

  useLayoutEffect(() => {
    function withdraw() {
      gate.cancel();
      setView(undefined);
      setPending(false);
      setStatus("主机证据已撤回");
    }
    function visibility() { if (document.visibilityState !== "visible") withdraw(); }
    document.addEventListener("visibilitychange", visibility);
    window.addEventListener("pagehide", withdraw);
    return () => {
      gate.cancel();
      document.removeEventListener("visibilitychange", visibility);
      window.removeEventListener("pagehide", withdraw);
    };
  }, [gate]);

  useLayoutEffect(() => {
    if (!view) return;
    const delay = hostInventoryDisplayDelay({ ...view, now: new Date().toISOString() });
    if (delay === undefined || delay <= 0) {
      setView(undefined);
      setStatus("主机证据已失效");
      return;
    }
    const timer = window.setTimeout(() => {
      setView(undefined);
      setStatus("主机证据已失效");
    }, delay);
    return () => window.clearTimeout(timer);
  }, [view]);

  async function read() {
    const active = gate.begin();
    if (!active) return;
    setPending(true);
    setView(undefined);
    setStatus("正在验证主机证据");
    try {
      const next = await fetchHostInventory(session, fetch, active.signal);
      if (!gate.finish(active)) return;
      setPending(false);
      if (next.state === "NOT_ENABLED") {
        setStatus("主机资产未启用");
        return;
      }
      const input = { session: next.session, evidence: next, now: new Date().toISOString() };
      const delay = hostInventoryDisplayDelay(input);
      if (delay === undefined || delay <= 0 || document.visibilityState !== "visible") {
        setStatus("诊断代码：HOST_INVENTORY_INVALID");
        return;
      }
      setView(input);
      setStatus("主机证据读取完成");
    } catch (cause) {
      if (!gate.finish(active)) return;
      setPending(false);
      const failure = cause instanceof ConsoleAPIError ? cause : new ConsoleAPIError("HOST_INVENTORY_INVALID");
      setStatus("主机证据读取失败：" + failure.code);
      if (failure.status === 401 || failure.status === 403 ||
          failure.code === "SESSION_CHANGED" || failure.code === "SESSION_UNVERIFIED" ||
          failure.code === "SESSION_FINGERPRINT_UNAVAILABLE" || failure.code === "HOST_INVENTORY_SCOPE_UNVERIFIED") {
        onAuthorityFailure(failure);
      }
    }
  }

  return <>
    <div className="panel">
      <button className="secondary-button" type="button" disabled={pending} onClick={() => void read()}>读取主机资产</button>
      <p role="status">{status}</p>
    </div>
    <HostInventoryPanel {...view} now={new Date().toISOString()} />
  </>;
}
