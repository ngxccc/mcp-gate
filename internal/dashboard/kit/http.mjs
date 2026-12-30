/**
 * Shared header-token-aware JSON HTTP client for zero-build ES module dashboards.
 * Reads the auth/CSRF token once from a <meta> tag (CSP-safe).
 */

export function createHttpClient({ metaName = "csrf-token", headerName = "X-CSRF-Token" } = {}) {
  const token = document.querySelector(`meta[name="${metaName}"]`)?.getAttribute("content") || "";

  async function request(url, init = {}) {
    const res = await fetch(url, { credentials: "same-origin", ...init });
    if (res.status === 401) {
      window.dispatchEvent(new CustomEvent("kit:unauthorized", { detail: { url } }));
    }
    if (!res.ok) {
      const text = await res.text();
      throw new Error(text || `HTTP ${res.status}`);
    }
    return res.json();
  }

  return {
    token,
    get: (url) => request(url),
    post: (url, body) =>
      request(url, {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          [headerName]: token,
        },
        body: JSON.stringify(body),
      }),
  };
}
