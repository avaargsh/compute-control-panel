// In-memory single-flight gate. A withdrawn read must never publish a result.
export function createReferenceReadGate() {
  let active: AbortController | undefined;
  return {
    begin(): AbortController | undefined {
      if (active) return undefined;
      active = new AbortController();
      return active;
    },
    finish(read: AbortController): boolean {
      if (active !== read || read.signal.aborted) return false;
      active = undefined;
      return true;
    },
    cancel(): void {
      const read = active;
      active = undefined;
      read?.abort();
    },
  };
}
