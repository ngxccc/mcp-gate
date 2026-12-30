/**
 * Tiny slice-based immutable state store separating UI state from server updates.
 */
export function createStore(initial) {
  let state = initial;
  const listeners = new Map();

  function notify(key) {
    const set = listeners.get(key);
    if (!set) return;
    for (const fn of set) fn();
  }

  return {
    getState() {
      return state;
    },
    set(patch) {
      const keys = Object.keys(patch);
      state = { ...state, ...patch };
      for (const k of keys) notify(k);
      notify("*");
    },
    subscribe(key, fn) {
      let set = listeners.get(key);
      if (!set) {
        set = new Set();
        listeners.set(key, set);
      }
      set.add(fn);
      return () => set.delete(fn);
    },
  };
}
