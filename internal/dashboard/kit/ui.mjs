/**
 * Shared Preact + HTM runtime and reusable UI primitives for zero-build
 * ES module dashboards.
 */
import { h, render, Component, Fragment } from "../vendor/preact.mjs";
import {
  useState,
  useEffect,
  useMemo,
  useCallback,
  useRef,
} from "../vendor/hooks.mjs";
import htm from "../vendor/htm.mjs";

export const html = htm.bind(h);
export {
  h,
  render,
  Component,
  Fragment,
  useState,
  useEffect,
  useMemo,
  useCallback,
  useRef,
};

/**
 * Subscribe a Preact component to a slice key (or "*") of a kit/store.mjs store.
 * @template T
 * @param {ReturnType<import("./store.mjs").createStore<T>>} store
 * @param {string} [key="*"]
 * @returns {T}
 */
export function useStoreSlice(store, key = "*") {
  const [snap, setSnap] = useState(() => store.getState());
  useEffect(() => store.subscribe(key, () => setSnap(store.getState())), [store, key]);
  return snap;
}

/**
 * @param {{ tone?: "default" | "ok" | "warn" | "danger", children: any }} props
 */
export function Badge({ tone = "default", children }) {
  const cls = tone === "default" ? "badge" : `badge ${tone}`;
  return html`<span class=${cls}>${children}</span>`;
}

/**
 * @param {{ text: string }} props
 */
export function EmptyState({ text }) {
  return html`<div class="muted">${text}</div>`;
}
