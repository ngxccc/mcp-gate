import { html, render, EmptyState } from './kit/ui.mjs';
import { bindRemoteAuth, renderRemoteAuth } from './remote-auth.mjs';

  const meta = document.querySelector('meta[name="mcp-gate-admin"]');
  const ADMIN = meta ? meta.content : '';
  let reveal = false;
  let realMcpUrl = '';
  let tunCfgDirty = false;
  let allowedCmds = [];
  let allowlistFilter = '';
  let editingCmdIdx = null;
  let allowlistSaving = false;
  let lastAllowlistRenderKey = '';

  const $ = (id) => document.getElementById(id);
  const THEME_KEY = 'mcp-gate-theme';
  const colorSchemeMedia = window.matchMedia('(prefers-color-scheme: dark)');

  function effectiveTheme() {
    const saved = document.documentElement.dataset.theme;
    if (saved === 'dark' || saved === 'light') return saved;
    return colorSchemeMedia.matches ? 'dark' : 'light';
  }

  function syncThemeBtn() {
    const mode = effectiveTheme();
    const label = mode === 'dark' ? 'Dark' : 'Light';
    const title = mode === 'dark' ? 'Switch to light theme' : 'Switch to dark theme';
    ['themeBtn', 'themeBtnMobile'].forEach((id) => {
      const btn = $(id);
      if (!btn) return;
      btn.textContent = label;
      btn.title = title;
    });
  }

  function initTheme() {
    try {
      const saved = localStorage.getItem(THEME_KEY);
      if (saved === 'dark' || saved === 'light') {
        document.documentElement.dataset.theme = saved;
      }
    } catch (_) {}
    syncThemeBtn();
  }

  function toggleTheme() {
    const next = effectiveTheme() === 'dark' ? 'light' : 'dark';
    document.documentElement.dataset.theme = next;
    try {
      localStorage.setItem(THEME_KEY, next);
    } catch (_) {}
    syncThemeBtn();
  }

  function esc(s) {
    return String(s ?? '').replace(/[&<>"']/g, (c) => ({
      '&': '&amp;',
      '<': '&lt;',
      '>': '&gt;',
      '"': '&quot;',
      "'": '&#39;',
    }[c]));
  }

  function hdrs(json) {
    return json
      ? { 'Content-Type': 'application/json', 'X-MCP-Gate-Admin': ADMIN }
      : { 'X-MCP-Gate-Admin': ADMIN };
  }

  function renderUrl() {
    const el = $('mcpUrl');
    if (!realMcpUrl) {
      el.value = '(waiting for tunnel URL...)';
      return;
    }
    el.value = reveal
      ? realMcpUrl
      : realMcpUrl.replace(/(\/mcp\/)[^/?#]+/, '$1••••••••••••');
  }

  function toggleReveal() {
    reveal = !reveal;
    $('revealBtn').textContent = reveal ? 'Hide' : 'Show';
    renderUrl();
  }

  function flashBtn(btn, label, variant) {
    if (!btn) return;
    const orig = btn.dataset.orig || btn.textContent;
    btn.dataset.orig = orig;
    if (btn._flashTimer) clearTimeout(btn._flashTimer);
    btn.classList.remove('btn-saved', 'btn-error');
    if (variant === 'saved') btn.classList.add('btn-saved');
    if (variant === 'error') btn.classList.add('btn-error');
    btn.textContent = label;
    btn._flashTimer = setTimeout(() => {
      btn.textContent = orig;
      btn.classList.remove('btn-saved', 'btn-error');
      btn._flashTimer = null;
    }, 1600);
  }

  async function copyText(text, btn) {
    if (!text) return;
    try {
      await navigator.clipboard.writeText(text);
      flashBtn(btn, 'Copied!');
    } catch (_) {
      const ta = document.createElement('textarea');
      ta.value = text;
      document.body.appendChild(ta);
      ta.select();
      document.execCommand('copy');
      document.body.removeChild(ta);
      flashBtn(btn, 'Copied!');
    }
  }

  function copyLink(btn) {
    copyText(realMcpUrl, btn);
  }

  function copyToken(btn) {
    const m = realMcpUrl.match(/\/mcp\/([^/?#]+)/);
    if (!m) return;
    copyText(decodeURIComponent(m[1]), btn);
  }

  function fmtUptime(s) {
    if (s < 60) return s + 's';
    if (s < 3600) return Math.floor(s / 60) + 'm ' + (s % 60) + 's';
    return Math.floor(s / 3600) + 'h ' + Math.floor((s % 3600) / 60) + 'm';
  }

  function fmtTime(iso) {
    if (!iso) return '';
    const dt = new Date(iso);
    if (Number.isNaN(dt.getTime())) return String(iso).slice(11, 19);
    return dt.toLocaleTimeString('en-GB', { hour12: false });
  }

  function fmtDuration(c) {
    if (typeof c.us === 'number' && c.us > 0 && c.us < 1000) {
      return c.us + 'µs';
    }
    if (typeof c.us === 'number' && c.us >= 1000 && c.us < 10000) {
      return (c.us / 1000).toFixed(1) + 'ms';
    }
    return (c.ms || 0) + 'ms';
  }

  function fmtTokens(c) {
    if (typeof c.accessTokens === 'number' || typeof c.refreshTokens === 'number') {
      return (c.accessTokens || 0) + 'A / ' + (c.refreshTokens || 0) + 'R';
    }
    return String(c.tokens ?? 0);
  }

  async function setTunnel(mode) {
    realMcpUrl = '';
    renderUrl();
    const r = await fetch('/api/set-tunnel', {
      method: 'POST',
      headers: hdrs(true),
      body: JSON.stringify({ mode }),
    });
    const d = await r.json();
    $('tunErr').textContent = d.success ? '' : (d.error || 'Failed');
    tick();
  }

  async function saveTunnelConfig(btn) {
    const publicUrl = $('publicUrlInput').value.trim();
    const cloudflareTunnel = $('cfTunnelInput').value.trim();
    const orig = btn ? (btn.dataset.orig || btn.textContent) : '';
    if (btn) {
      btn.dataset.orig = orig;
      btn.disabled = true;
      btn.textContent = 'Saving...';
    }
    try {
      const r = await fetch('/api/set-tunnel', {
        method: 'POST',
        headers: hdrs(true),
        body: JSON.stringify({ publicUrl, cloudflareTunnel }),
      });
      const d = await r.json();
      $('tunErr').textContent = d.success ? '' : (d.error || 'Failed');
      if (d.success) {
        tunCfgDirty = false;
        flashBtn(btn, 'Saved!', 'saved');
      } else {
        flashBtn(btn, 'Failed', 'error');
      }
      tick();
    } catch (err) {
      $('tunErr').textContent = err && err.message ? err.message : 'Failed to save tunnel config';
      flashBtn(btn, 'Failed', 'error');
    } finally {
      if (btn) btn.disabled = false;
    }
  }

  async function addWorkspace(overridePath) {
    const p = (overridePath || $('projectPath').value).trim();
    const name = overridePath ? '' : $('wsName').value.trim();
    if (!p) return;
    const r = await fetch('/api/workspaces', {
      method: 'POST',
      headers: hdrs(true),
      body: JSON.stringify({ name, path: p }),
    });
    const d = await r.json();
    $('projMsg').textContent = d.success ? '' : (d.error || 'Failed');
    if (d.success && !overridePath) {
      $('wsName').value = '';
      $('projectPath').value = '';
    }
    tick();
  }

  async function removeWorkspace(name) {
    if (!name) return;
    const r = await fetch('/api/workspaces/remove', {
      method: 'POST',
      headers: hdrs(true),
      body: JSON.stringify({ name }),
    });
    const d = await r.json();
    $('projMsg').textContent = d.success ? '' : (d.error || 'Failed');
    tick();
  }

  async function removeRecent(path) {
    if (!path) return;
    const r = await fetch('/api/recents/remove', {
      method: 'POST',
      headers: hdrs(true),
      body: JSON.stringify({ path }),
    });
    const d = await r.json();
    $('projMsg').textContent = d.success ? '' : (d.error || 'Failed');
    tick();
  }

  async function addSkillsDir() {
    const p = $('skillsDirInput').value.trim();
    if (!p) return;
    const r = await fetch('/api/skills-dirs', {
      method: 'POST',
      headers: hdrs(true),
      body: JSON.stringify({ path: p }),
    });
    const d = await r.json();
    $('skillsMsg').textContent = d.success ? '' : (d.error || 'Failed');
    if (d.success) $('skillsDirInput').value = '';
    tick();
  }

  async function removeSkillsDir(p) {
    if (!p) return;
    const r = await fetch('/api/skills-dirs/remove', {
      method: 'POST',
      headers: hdrs(true),
      body: JSON.stringify({ path: p }),
    });
    const d = await r.json();
    $('skillsMsg').textContent = d.success ? '' : (d.error || 'Failed');
    tick();
  }

  async function saveSetting(key, val) {
    const body = {};
    body[key] = val;
    await fetch('/api/settings', {
      method: 'POST',
      headers: hdrs(true),
      body: JSON.stringify(body),
    });
    tick();
  }

  async function confirmToggle(el, key, val, msg) {
    if (val && !confirm(msg)) {
      el.checked = false;
      return;
    }
    await saveSetting(key, val);
  }

  function isValidCmdName(name) {
    return !!name && !/[\s/\\]/.test(name);
  }

  function setAllowlistErr(msg) {
    const el = $('allowlistErr');
    if (el) el.textContent = msg || '';
  }

  function renderAllowlist(force) {
    const box = $('allowlistChips');
    if (!box) return;
    const q = allowlistFilter.trim().toLowerCase();
    const key = JSON.stringify(allowedCmds) + '|' + q + '|' + String(editingCmdIdx);
    if (!force && key === lastAllowlistRenderKey) return;
    lastAllowlistRenderKey = key;

    const visible = [];
    for (let i = 0; i < allowedCmds.length; i++) {
      const cmd = allowedCmds[i];
      if (!q || cmd.toLowerCase().includes(q)) {
        visible.push({ cmd, idx: i });
      }
    }

    const pill = $('allowlistCountPill');
    if (pill) {
      pill.textContent = q
        ? visible.length + ' / ' + allowedCmds.length + ' commands'
        : allowedCmds.length + ' command' + (allowedCmds.length === 1 ? '' : 's');
    }

    if (!visible.length) {
      render(
        html`<div class="muted cmd-empty">
          ${allowedCmds.length
            ? `No commands match "${allowlistFilter.trim()}".`
            : 'No commands in allowlist.'}
        </div>`,
        box,
      );
      return;
    }

    render(
      html`${visible.map(({ cmd, idx }) =>
        editingCmdIdx === idx
          ? html`
              <span class="cmd-chip editing" key=${`edit-${idx}`} data-cmd-idx=${idx}>
                <input
                  type="text"
                  class="cmd-chip-edit mono"
                  data-cmd-edit=${idx}
                  value=${cmd}
                  aria-label=${`Rename command ${cmd}`}
                />
              </span>
            `
          : html`
              <span class="cmd-chip" key=${`${idx}-${cmd}`} data-cmd-idx=${idx}>
                <button
                  type="button"
                  class="cmd-chip-name mono"
                  data-cmd-start-edit=${idx}
                  title="Click to rename"
                >
                  ${cmd}
                </button>
                <button
                  type="button"
                  class="cmd-chip-rm"
                  data-cmd-remove=${idx}
                  aria-label=${`Remove ${cmd}`}
                  title="Remove"
                >
                  ×
                </button>
              </span>
            `,
      )}`,
      box,
    );

    if (editingCmdIdx !== null) {
      const inp = box.querySelector('input[data-cmd-edit]');
      if (inp) {
        inp.focus();
        inp.select();
      }
    }
  }

  async function persistAllowlist(nextList, prevList) {
    allowlistSaving = true;
    allowedCmds = nextList;
    renderAllowlist(true);
    try {
      const r = await fetch('/api/settings', {
        method: 'POST',
        headers: hdrs(true),
        body: JSON.stringify({ allowedCommands: nextList }),
      });
      if (!r.ok) {
        let msg = 'HTTP ' + r.status;
        try {
          const d = await r.json();
          if (d && d.error) msg = d.error;
        } catch (_) {}
        throw new Error(msg);
      }
      const d = await r.json();
      if (Array.isArray(d.allowedCommands)) {
        allowedCmds = d.allowedCommands;
      }
      renderAllowlist(true);
      return true;
    } catch (err) {
      if (prevList) {
        allowedCmds = prevList;
        renderAllowlist(true);
      }
      setAllowlistErr(err && err.message ? err.message : 'Failed to save allowlist');
      return false;
    } finally {
      allowlistSaving = false;
    }
  }

  async function addAllowlistCommands() {
    const inp = $('allowlistAddInput');
    if (!inp) return;
    const raw = inp.value;
    const tokens = raw.split(/[\s,;]+/).map((s) => s.trim()).filter(Boolean);
    if (!tokens.length) return;

    const existing = new Set(allowedCmds);
    const added = [];
    const invalid = [];
    const dupes = [];
    for (const tok of tokens) {
      if (!isValidCmdName(tok)) {
        invalid.push(tok);
      } else if (existing.has(tok)) {
        dupes.push(tok);
      } else {
        existing.add(tok);
        added.push(tok);
      }
    }

    if (!added.length) {
      const msgs = [];
      if (invalid.length) msgs.push('Invalid base name(s): ' + invalid.join(', '));
      if (dupes.length) msgs.push('Already in allowlist: ' + dupes.join(', '));
      setAllowlistErr(msgs.join(' · '));
      return;
    }

    const prev = allowedCmds.slice();
    const next = allowedCmds.concat(added);
    const ok = await persistAllowlist(next, prev);
    if (ok) {
      inp.value = '';
      const notes = [];
      if (invalid.length) notes.push('Skipped invalid: ' + invalid.join(', '));
      if (dupes.length) notes.push('Skipped duplicate: ' + dupes.join(', '));
      setAllowlistErr(notes.join(' · '));
      flashBtn($('addAllowlistBtn'), 'Added!', 'saved');
    }
  }

  async function removeAllowlistCommand(idx) {
    if (idx < 0 || idx >= allowedCmds.length) return;
    editingCmdIdx = null;
    setAllowlistErr('');
    const prev = allowedCmds.slice();
    const next = allowedCmds.filter((_, i) => i !== idx);
    await persistAllowlist(next, prev);
  }

  function startEditAllowlistCommand(idx) {
    if (idx < 0 || idx >= allowedCmds.length) return;
    setAllowlistErr('');
    editingCmdIdx = idx;
    renderAllowlist(true);
  }

  function cancelEditAllowlistCommand() {
    if (editingCmdIdx === null) return;
    editingCmdIdx = null;
    renderAllowlist(true);
  }

  async function commitEditAllowlistCommand(idx, rawVal) {
    if (editingCmdIdx !== idx) return;
    editingCmdIdx = null;
    const nextName = String(rawVal || '').trim();
    const prevName = allowedCmds[idx];
    if (!nextName || nextName === prevName) {
      renderAllowlist(true);
      return;
    }
    if (!isValidCmdName(nextName)) {
      setAllowlistErr('Invalid command name "' + nextName + '" (base name only, no spaces or slashes).');
      renderAllowlist(true);
      return;
    }
    if (allowedCmds.some((c, i) => i !== idx && c === nextName)) {
      setAllowlistErr('"' + nextName + '" is already in the allowlist.');
      renderAllowlist(true);
      return;
    }
    setAllowlistErr('');
    const prev = allowedCmds.slice();
    const next = allowedCmds.slice();
    next[idx] = nextName;
    await persistAllowlist(next, prev);
  }

  async function resetAllowlistDefaults(btn) {
    if (!confirm('Reset Command Allowlist to default commands?')) return;
    editingCmdIdx = null;
    allowlistSaving = true;
    setAllowlistErr('');
    try {
      const r = await fetch('/api/settings', {
        method: 'POST',
        headers: hdrs(true),
        body: JSON.stringify({ resetAllowedCommands: true }),
      });
      if (!r.ok) throw new Error('HTTP ' + r.status);
      const d = await r.json();
      allowedCmds = Array.isArray(d.allowedCommands) ? d.allowedCommands : [];
      allowlistFilter = '';
      if ($('allowlistFilterInput')) $('allowlistFilterInput').value = '';
      renderAllowlist(true);
      flashBtn(btn, 'Reset!', 'saved');
    } catch (err) {
      setAllowlistErr(err && err.message ? err.message : 'Failed to reset allowlist');
      flashBtn(btn, 'Failed', 'error');
    } finally {
      allowlistSaving = false;
    }
  }

  async function stopJob(id) {
    await fetch('/api/stop-job', {
      method: 'POST',
      headers: hdrs(true),
      body: JSON.stringify({ id }),
    });
    tick();
  }

  async function revokeClient(id) {
    await fetch('/api/oauth/revoke', {
      method: 'POST',
      headers: hdrs(true),
      body: JSON.stringify({ clientId: id }),
    });
    tick();
  }

  async function tick() {
    try {
      const r = await fetch('/api/dashboard', { headers: hdrs(false) });
      if (!r.ok) throw new Error('HTTP ' + r.status);
      const d = await r.json();

      $('statusDot').className = 'dot';
      $('statusText').textContent = 'ONLINE v' + d.version;
      $('uptimePill').textContent = 'Uptime: ' + fmtUptime(d.uptimeSec);

      $('jailBanner').style.display = d.skipJail ? 'block' : 'none';
      $('rawBanner').style.display = (d.shellEnabled && d.allowRawShell) ? 'block' : 'none';

      realMcpUrl = d.mcpUrl || d.localMcpUrl || '';
      renderUrl();
      const pubIn = $('publicUrlInput');
      if (pubIn && !tunCfgDirty && document.activeElement !== pubIn) pubIn.value = d.staticPublicUrl || '';
      const cfIn = $('cfTunnelInput');
      if (cfIn && !tunCfgDirty && document.activeElement !== cfIn) cfIn.value = d.cloudflareTunnel || '';
      if (d.configFile && $('cfgFilePath')) $('cfgFilePath').textContent = d.configFile;
      $('tunErr').textContent = d.tunnelError || '';
      $('tunCF').classList.toggle('active', d.tunnelMode === 'cloudflare');
      $('tunTS').classList.toggle('active', d.tunnelMode === 'funnel');
      $('tunNone').classList.toggle('active', d.tunnelMode === 'none');

      $('stTools').textContent = d.toolsCount;
      $('stCalls').textContent = d.totalCalls;
      $('stErrors').textContent = d.totalErrors;
      $('stSessions').textContent = d.sseSessions;
      $('stClients').textContent = (d.oauthClients || []).length;
      if ($('stRespBytes')) $('stRespBytes').textContent = fmtBytes(d.totalRespBytes || 0);
      if ($('stTruncRate')) {
        const rate = d.totalCalls > 0 ? ((d.totalTruncated || 0) * 100 / d.totalCalls).toFixed(1) + '%' : '0%';
        $('stTruncRate').textContent = rate;
      }

      if ($('navWsBadge')) $('navWsBadge').textContent = (d.workspaces || []).length;
      if ($('navSkillsBadge')) $('navSkillsBadge').textContent = d.skillsCount || 0;

      // Per-tool telemetry breakdown table
      if ($('toolStatsBody')) {
        const entries = Object.entries(d.byTool || {}).sort((a, b) => (b[1].calls - a[1].calls) || a[0].localeCompare(b[0]));
        if ($('toolStatsPill')) $('toolStatsPill').textContent = entries.length + ' active tool(s)';
        render(
          entries.length
            ? html`${entries.map(
                ([name, st]) => html`
                  <tr key=${name}>
                    <td class="mono">${name}</td>
                    <td>${st.calls}</td>
                    <td class=${st.errors > 0 ? 'fail' : 'muted'}>${st.errors}</td>
                    <td class="mono muted">${fmtBytes(st.totalRespBytes)}</td>
                    <td class="mono muted">${fmtBytes(st.maxRespBytes)}</td>
                    <td>
                      ${st.truncated > 0
                        ? html`<span class="trunc-badge">${st.truncated}</span>`
                        : html`<span class="muted">0</span>`}
                    </td>
                  </tr>
                `,
              )}`
            : html`<tr><td colSpan=${6} class="muted">No tool calls recorded yet.</td></tr>`,
          $('toolStatsBody'),
        );
      }

      $('togRO').checked = d.readOnly;
      $('togShell').checked = d.shellEnabled;
      if ($('togLSP')) $('togLSP').checked = !!d.lspEnabled;
      if ($('togRemoteDash')) $('togRemoteDash').checked = !!d.remoteDashboard;
      if ($('logoutForm')) $('logoutForm').style.display = d.isRemoteSession ? 'block' : 'none';
      if ($('logoutFormMobile')) $('logoutFormMobile').style.display = d.isRemoteSession ? 'block' : 'none';
      renderRemoteAuth({ $, esc, fmtTime }, d);
      if ($('lspDesc')) {
        const avail = Object.values(d.lspAvailable || {});
        const active = (d.lspActive || []).map((x) => x.language + ':' + x.binary);
        const parts = [];
        if (avail.length) parts.push('Detected: ' + avail.join(', '));
        if (active.length) parts.push('Active: ' + active.join(', '));
        $('lspDesc').textContent = parts.length
          ? parts.join(' · ') + ' (idle auto-stop 5m).'
          : 'No language servers detected on PATH (gopls, vtsls, rust-analyzer, pyright, clangd).';
      }
      $('togRaw').checked = d.allowRawShell;
      $('togJail').checked = d.skipJail;

      const alState = $('allowlistStatePill');
      if (alState) {
        if (!d.shellEnabled) {
          alState.textContent = 'INACTIVE · SHELL OFF';
          alState.className = 'pill pill-muted';
          alState.style.display = '';
        } else if (d.allowRawShell) {
          alState.textContent = 'BYPASSED · RAW SHELL';
          alState.className = 'pill pill-warn';
          alState.style.display = '';
        } else {
          alState.style.display = 'none';
        }
      }

      if (!allowlistSaving && editingCmdIdx === null) {
        allowedCmds = Array.isArray(d.allowedCommands) ? d.allowedCommands.slice() : [];
        renderAllowlist(false);
      }

      const workspaces = d.workspaces || [];
      const wsPaths = new Set(workspaces.map((w) => w.path));
      $('wsModePill').textContent = d.workspaceRequired
        ? workspaces.length + ' · param required'
        : (workspaces.length === 1 ? '1 · optional' : '0 registered');

      render(
        workspaces.length
          ? html`${workspaces.map(
              (w) => html`
                <div class="ws-item" key=${w.name}>
                  <div class="ws-meta">
                    <span class="ws-badge mono">${w.name}</span>
                    <span class="ws-path mono" title=${w.path}>${w.path}</span>
                  </div>
                  <button
                    class="danger ws-rm-btn"
                    data-ws-remove=${w.name}
                    disabled=${workspaces.length <= 1}
                    title=${workspaces.length <= 1 ? 'Cannot remove the only workspace' : undefined}
                  >
                    Remove
                  </button>
                </div>
              `,
            )}`
          : html`<${EmptyState} text="No workspaces registered." />`,
        $('wsList'),
      );

      const extraRecents = (d.recentProjects || []).filter((p) => !wsPaths.has(p)).slice(0, 4);
      render(
        extraRecents.length
          ? html`${extraRecents.map(
              (p) => html`
                <div class="recent-row" key=${p}>
                  <button class="recent-btn" data-project=${p}>
                    <span>${p}</span>
                    <span>+ ADD</span>
                  </button>
                  <button
                    class="danger recent-rm-btn"
                    data-recent-remove=${p}
                    title="Remove from recent projects"
                  >
                    ×
                  </button>
                </div>
              `,
            )}`
          : null,
        $('recents'),
      );

      const skillsDirs = d.skillsDirs || [];
      $('skillsCountPill').textContent = (d.skillsCount || 0) + ' skill(s)';
      render(
        skillsDirs.length
          ? html`${skillsDirs.map(
              (p) => html`
                <div class="ws-item" key=${p}>
                  <div class="ws-meta">
                    <span class="ws-path mono" title=${p}>${p}</span>
                  </div>
                  <button class="danger ws-rm-btn" data-skills-remove=${p}>Remove</button>
                </div>
              `,
            )}`
          : html`<${EmptyState} text="No skills directories configured." />`,
        $('skillsDirsList'),
      );

      const pend = d.oauthPending || [];
      render(
        pend.length
          ? html`${pend.map(
              (p, idx) => html`
                <div class="row pending-item" key=${`${p.ClientID}-${idx}`}>
                  <span class="mono">${`${p.ClientName || p.ClientID} → ${p.RedirectURI}`}</span>
                </div>
              `,
            )}`
          : null,
        $('oauthPending'),
      );

      const clients = d.oauthClients || [];
      render(
        clients.length
          ? html`${clients.map(
              (c) => html`
                <tr key=${c.clientId}>
                  <td class="mono">${c.clientId}</td>
                  <td>${c.clientName || '-'}</td>
                  <td>${c.authMethod}</td>
                  <td>${fmtTokens(c)}</td>
                  <td>
                    <button class="danger" data-revoke=${c.clientId}>Revoke</button>
                  </td>
                </tr>
              `,
            )}`
          : html`<tr><td colSpan=${5} class="muted">No registered OAuth clients.</td></tr>`,
        $('oauthBody'),
      );

      const jobs = d.jobs || [];
      const runningJobs = jobs.filter((j) => j.status === 'running').length;
      const jobsBadge = $('navJobsBadge');
      if (jobsBadge) {
        const badgeCount = runningJobs || jobs.length;
        jobsBadge.textContent = badgeCount;
        jobsBadge.style.display = badgeCount > 0 ? '' : 'none';
      }
      if ($('jobsCountPill')) $('jobsCountPill').textContent = runningJobs ? runningJobs + ' running' : jobs.length + ' job(s)';
      render(
        jobs.length
          ? html`${jobs.map(
              (j) => html`
                <tr key=${j.id}>
                  <td class="mono">${j.id}</td>
                  <td class="mono muted">${j.workspace || '-'}</td>
                  <td class="mono">${j.command}</td>
                  <td>${j.status}</td>
                  <td>
                    ${j.status === 'running'
                      ? html`<button class="danger" data-stop-job=${j.id}>Stop</button>`
                      : null}
                  </td>
                </tr>
              `,
            )}`
          : html`<tr><td colSpan=${5} class="muted">No background jobs.</td></tr>`,
        $('jobsBody'),
      );

      const lspActive = d.lspActive || [];
      if ($('lspCountPill')) $('lspCountPill').textContent = lspActive.length + ' active';
      if ($('lspBody')) {
        render(
          lspActive.length
            ? html`${lspActive.map(
                (s) => html`
                  <tr key=${`${s.workspace}:${s.language}`}>
                    <td class="mono">${s.workspace}</td>
                    <td>${s.language}</td>
                    <td class="mono muted">${s.binary}</td>
                    <td class="muted">${fmtUptime(s.idleSec || 0)}</td>
                  </tr>
                `,
              )}`
            : html`<tr><td colSpan=${4} class="muted">No active LSP servers (enable LSP Diagnostics in Workspaces & Security).</td></tr>`,
          $('lspBody'),
        );
      }

      function fmtBytes(n) {
        if (!n) return '-';
        if (n < 1024) return n + ' B';
        if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB';
        return (n / (1024 * 1024)).toFixed(2) + ' MB';
      }

      const calls = d.recentCalls || [];
      render(
        calls.length
          ? html`${calls.slice(0, 30).map(
              (c, idx) => html`
                <tr key=${`${c.ts}-${c.tool}-${idx}`}>
                  <td class="muted mono">${fmtTime(c.ts)}</td>
                  <td class="mono muted">${c.workspace || '-'}</td>
                  <td class="mono">${c.tool}</td>
                  <td class=${c.ok ? 'ok' : 'fail'}>${c.ok ? 'OK' : 'ERR'}</td>
                  <td class="muted">${fmtDuration(c)}</td>
                  <td class="muted mono">
                    ${fmtBytes(c.respBytes)}
                    ${c.truncated ? html` <span class="trunc-badge">TRUNC</span>` : null}
                  </td>
                  <td class="muted mono">${c.detail || ''}</td>
                </tr>
              `,
            )}`
          : html`<tr><td colSpan=${7} class="muted">No tool calls yet.</td></tr>`,
        $('callsBody'),
      );
    } catch (_) {
      $('statusDot').className = 'dot err';
      $('statusText').textContent = 'DISCONNECTED';
    }
  }

  // Navigation tabs (sidebar on desktop, underline tabs on narrow screens)
  const TAB_ORDER = ['overview', 'security', 'skills', 'activity'];
  function setActiveTab(name, updateHash) {
    if (!TAB_ORDER.includes(name)) name = 'overview';
    document.querySelectorAll('.nav-item[data-tab]').forEach((btn) => {
      const on = btn.dataset.tab === name;
      btn.classList.toggle('active', on);
      btn.setAttribute('aria-selected', on ? 'true' : 'false');
    });
    document.querySelectorAll('.tab-panel[data-panel]').forEach((panel) => {
      panel.classList.toggle('active', panel.dataset.panel === name);
    });
    try { localStorage.setItem('mcp-gate-tab', name); } catch (_) {}
    if (updateHash && location.hash !== '#' + name) {
      history.replaceState(null, '', '#' + name);
    }
  }
  function initTabs() {
    const hashTab = (location.hash || '').replace(/^#/, '');
    let saved = '';
    try { saved = localStorage.getItem('mcp-gate-tab') || ''; } catch (_) {}
    setActiveTab(TAB_ORDER.includes(hashTab) ? hashTab : (TAB_ORDER.includes(saved) ? saved : 'overview'), false);
    document.querySelectorAll('.nav-item[data-tab]').forEach((btn) => {
      btn.addEventListener('click', () => setActiveTab(btn.dataset.tab, true));
    });
    window.addEventListener('hashchange', () => {
      const next = (location.hash || '').replace(/^#/, '');
      if (TAB_ORDER.includes(next)) setActiveTab(next, false);
    });
    window.addEventListener('keydown', (e) => {
      if (e.metaKey || e.ctrlKey || e.altKey) return;
      const tag = (document.activeElement && document.activeElement.tagName) || '';
      if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return;
      const idx = parseInt(e.key, 10) - 1;
      if (idx >= 0 && idx < TAB_ORDER.length) setActiveTab(TAB_ORDER[idx], true);
    });
  }

  // Static event bindings
  $('themeBtn').addEventListener('click', toggleTheme);
  if ($('themeBtnMobile')) $('themeBtnMobile').addEventListener('click', toggleTheme);
  if (colorSchemeMedia.addEventListener) {
    colorSchemeMedia.addEventListener('change', syncThemeBtn);
  }
  document.querySelectorAll('[data-tunnel]').forEach((btn) => {
    btn.addEventListener('click', () => setTunnel(btn.dataset.tunnel));
  });
  $('revealBtn').addEventListener('click', toggleReveal);
  $('copyTokBtn').addEventListener('click', (e) => copyToken(e.currentTarget));
  $('copyLinkBtn').addEventListener('click', (e) => copyLink(e.currentTarget));
  $('saveTunCfgBtn').addEventListener('click', (e) => saveTunnelConfig(e.currentTarget));
  $('publicUrlInput').addEventListener('input', () => { tunCfgDirty = true; });
  $('cfTunnelInput').addEventListener('input', () => { tunCfgDirty = true; });
  $('publicUrlInput').addEventListener('keydown', (e) => {
    if (e.key === 'Enter') saveTunnelConfig($('saveTunCfgBtn'));
  });
  $('cfTunnelInput').addEventListener('keydown', (e) => {
    if (e.key === 'Enter') saveTunnelConfig($('saveTunCfgBtn'));
  });
  $('addWsBtn').addEventListener('click', () => addWorkspace());
  $('projectPath').addEventListener('keydown', (e) => {
    if (e.key === 'Enter') addWorkspace();
  });
  $('wsName').addEventListener('keydown', (e) => {
    if (e.key === 'Enter') addWorkspace();
  });
  $('togRO').addEventListener('change', (e) => saveSetting('readOnly', e.target.checked));
  $('togShell').addEventListener('change', (e) => saveSetting('shellEnabled', e.target.checked));
  if ($('togLSP')) $('togLSP').addEventListener('change', (e) => saveSetting('lspEnabled', e.target.checked));
  if ($('togRemoteDash')) $('togRemoteDash').addEventListener('change', (e) => saveSetting('remoteDashboard', e.target.checked));
  bindRemoteAuth({ $, hdrs, flashBtn, onUpdate: tick });
  $('togRaw').addEventListener('change', (e) =>
    confirmToggle(
      e.target,
      'allowRawShell',
      e.target.checked,
      'Enable Raw Shell (/bin/sh -c)? Any command can run on this machine.'
    )
  );
  $('togJail').addEventListener('change', (e) =>
    confirmToggle(
      e.target,
      'skipJail',
      e.target.checked,
      'Disable Folder Jail? AI clients will access your entire filesystem.'
    )
  );
  if ($('addAllowlistBtn')) $('addAllowlistBtn').addEventListener('click', addAllowlistCommands);
  if ($('allowlistAddInput')) {
    $('allowlistAddInput').addEventListener('keydown', (e) => {
      if (e.key === 'Enter') {
        e.preventDefault();
        addAllowlistCommands();
      }
    });
  }
  if ($('allowlistFilterInput')) {
    $('allowlistFilterInput').addEventListener('input', (e) => {
      allowlistFilter = e.target.value || '';
      renderAllowlist(false);
    });
  }
  if ($('resetAllowlistBtn')) {
    $('resetAllowlistBtn').addEventListener('click', (e) => resetAllowlistDefaults(e.currentTarget));
  }
  if ($('allowlistChips')) {
    $('allowlistChips').addEventListener('click', (e) => {
      const rmBtn = e.target.closest('button[data-cmd-remove]');
      if (rmBtn) {
        removeAllowlistCommand(Number(rmBtn.dataset.cmdRemove));
        return;
      }
      const editBtn = e.target.closest('button[data-cmd-start-edit]');
      if (editBtn) {
        startEditAllowlistCommand(Number(editBtn.dataset.cmdStartEdit));
      }
    });
    $('allowlistChips').addEventListener('keydown', (e) => {
      const inp = e.target.closest('input[data-cmd-edit]');
      if (!inp) return;
      if (e.key === 'Enter') {
        e.preventDefault();
        commitEditAllowlistCommand(Number(inp.dataset.cmdEdit), inp.value);
      } else if (e.key === 'Escape') {
        e.preventDefault();
        cancelEditAllowlistCommand();
      }
    });
    $('allowlistChips').addEventListener('focusout', (e) => {
      const inp = e.target.closest('input[data-cmd-edit]');
      if (!inp) return;
      commitEditAllowlistCommand(Number(inp.dataset.cmdEdit), inp.value);
    });
  }
  $('addSkillsDirBtn').addEventListener('click', addSkillsDir);
  $('skillsDirInput').addEventListener('keydown', (e) => {
    if (e.key === 'Enter') addSkillsDir();
  });

  // Delegated listeners for dynamically rendered lists
  $('skillsDirsList').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-skills-remove]');
    if (btn) removeSkillsDir(btn.dataset.skillsRemove);
  });
  $('wsList').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-ws-remove]');
    if (btn) removeWorkspace(btn.dataset.wsRemove);
  });
  $('recents').addEventListener('click', (e) => {
    const rmBtn = e.target.closest('button[data-recent-remove]');
    if (rmBtn) {
      removeRecent(rmBtn.dataset.recentRemove);
      return;
    }
    const btn = e.target.closest('button[data-project]');
    if (btn) addWorkspace(btn.dataset.project);
  });
  $('oauthBody').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-revoke]');
    if (btn) revokeClient(btn.dataset.revoke);
  });
  $('jobsBody').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-stop-job]');
    if (btn) stopJob(btn.dataset.stopJob);
  });

  initTheme();
  initTabs();
  tick();
  setInterval(tick, 2000);
