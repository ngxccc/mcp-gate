/**
 * Coalesced SSE client that batches bursty named events into a single rAF flush.
 */
export function connectSSE(url, handlers) {
  const es = new EventSource(url);
  const pending = new Set();
  let rafId = 0;

  const schedule = (eventName) => {
    pending.add(eventName);
    if (rafId) return;
    rafId = requestAnimationFrame(() => {
      rafId = 0;
      const batch = Array.from(pending);
      pending.clear();
      for (const name of batch) {
        const fn = handlers[name];
        if (fn) fn();
      }
    });
  };

  for (const name of Object.keys(handlers)) {
    es.addEventListener(name, () => schedule(name));
  }

  return () => {
    if (rafId) cancelAnimationFrame(rafId);
    es.close();
  };
}
