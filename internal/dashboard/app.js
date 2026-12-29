(() => {
  'use strict';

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
      box.innerHTML = '<div class="muted cmd-empty">' +
        (allowedCmds.length ? 'No commands match "' + esc(allowlistFilter.trim()) + '".' : 'No commands in allowlist.') +
        '</div>';
      return;
    }

    box.innerHTML = visible.map(({ cmd, idx }) => {
      if (editingCmdIdx === idx) {
        return '<span class="cmd-chip editing" data-cmd-idx="' + idx + '">' +
          '<input type="text" class="cmd-chip-edit mono" data-cmd-edit="' + idx + '" value="' + esc(cmd) + '" aria-label="Rename command ' + esc(cmd) + '">' +
          '</span>';
      }
      return '<span class="cmd-chip" data-cmd-idx="' + idx + '">' +
        '<button type="button" class="cmd-chip-name mono" data-cmd-start-edit="' + idx + '" title="Click to rename">' + esc(cmd) + '</button>' +
        '<button type="button" class="cmd-chip-rm" data-cmd-remove="' + idx + '" aria-label="Remove ' + esc(cmd) + '" title="Remove">×</button>' +
        '</span>';
    }).join('');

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
        $('toolStatsBody').innerHTML = entries.length ? entries.map(([name, st]) =>
          '<tr><td class="mono">' + esc(name) +
          '</td><td>' + st.calls +
          '</td><td class="' + (st.errors > 0 ? 'fail' : 'muted') + '">' + st.errors +
          '</td><td class="mono muted">' + esc(fmtBytes(st.totalRespBytes)) +
          '</td><td class="mono muted">' + esc(fmtBytes(st.maxRespBytes)) +
          '</td><td>' + (st.truncated > 0 ? '<span class="trunc-badge">' + st.truncated + '</span>' : '<span class="muted">0</span>') +
          '</td></tr>'
        ).join('') : '<tr><td colspan="6" class="muted">No tool calls recorded yet.</td></tr>';
      }

      $('togRO').checked = d.readOnly;
      $('togShell').checked = d.shellEnabled;
      if ($('togLSP')) $('togLSP').checked = !!d.lspEnabled;
      if ($('togRemoteDash')) $('togRemoteDash').checked = !!d.remoteDashboard;
      if ($('logoutForm')) $('logoutForm').style.display = d.isRemoteSession ? 'block' : 'none';
      if ($('pwStatusPill')) {
        $('pwStatusPill').textContent = d.hasDashboardPassword ? 'Password set' : 'Password not set';
        $('pwStatusPill').className = d.hasDashboardPassword ? 'pill ok' : 'pill';
      }
      if ($('clearDashPwBtn')) $('clearDashPwBtn').disabled = !d.hasDashboardPassword;
      const pks = Array.isArray(d.passkeys) ? d.passkeys : [];
      if ($('passkeyCountPill')) {
        $('passkeyCountPill').textContent = pks.length + ' passkey' + (pks.length === 1 ? '' : 's');
      }
      if ($('passkeyList')) {
        $('passkeyList').innerHTML = pks.length ? pks.map((pk) =>
          '<div class="ws-item">' +
            '<div class="ws-meta">' +
              '<span class="ws-badge">' + esc(pk.name || 'Passkey') + '</span>' +
              '<span class="ws-path mono muted">Added ' + esc(fmtTime(pk.createdAt)) + '</span>' +
            '</div>' +
            '<button class="danger ws-rm-btn" data-passkey-remove="' + esc(pk.id) + '">Remove</button>' +
          '</div>'
        ).join('') : '<div class="muted">No passkeys registered yet.</div>';
      }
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

      $('wsList').innerHTML = workspaces.length ? workspaces.map((w) =>
        '<div class="ws-item">' +
          '<div class="ws-meta">' +
            '<span class="ws-badge mono">' + esc(w.name) + '</span>' +
            '<span class="ws-path mono" title="' + esc(w.path) + '">' + esc(w.path) + '</span>' +
          '</div>' +
          '<button class="danger ws-rm-btn" data-ws-remove="' + esc(w.name) + '"' +
          (workspaces.length <= 1 ? ' disabled title="Cannot remove the only workspace"' : '') +
          '>Remove</button>' +
        '</div>'
      ).join('') : '<div class="muted">No workspaces registered.</div>';

      const extraRecents = (d.recentProjects || []).filter((p) => !wsPaths.has(p)).slice(0, 4);
      $('recents').innerHTML = extraRecents.length ? extraRecents.map((p) =>
        '<div class="recent-row">' +
          '<button class="recent-btn" data-project="' + esc(p) + '"><span>' + esc(p) + '</span><span>+ ADD</span></button>' +
          '<button class="danger recent-rm-btn" data-recent-remove="' + esc(p) + '" title="Remove from recent projects">×</button>' +
        '</div>'
      ).join('') : '';

      const skillsDirs = d.skillsDirs || [];
      $('skillsCountPill').textContent = (d.skillsCount || 0) + ' skill(s)';
      $('skillsDirsList').innerHTML = skillsDirs.length ? skillsDirs.map((p) =>
        '<div class="ws-item">' +
          '<div class="ws-meta"><span class="ws-path mono" title="' + esc(p) + '">' + esc(p) + '</span></div>' +
          '<button class="danger ws-rm-btn" data-skills-remove="' + esc(p) + '">Remove</button>' +
        '</div>'
      ).join('') : '<div class="muted">No skills directories configured.</div>';

      const pend = d.oauthPending || [];
      $('oauthPending').innerHTML = pend.length ? pend.map((p) =>
        '<div class="row pending-item"><span class="mono">' +
        esc(p.ClientName || p.ClientID) + ' → ' + esc(p.RedirectURI) + '</span></div>'
      ).join('') : '';

      const clients = d.oauthClients || [];
      $('oauthBody').innerHTML = clients.length ? clients.map((c) =>
        '<tr><td class="mono">' + esc(c.clientId) + '</td><td>' + esc(c.clientName || '-') +
        '</td><td>' + esc(c.authMethod) + '</td><td>' + esc(fmtTokens(c)) +
        '</td><td><button class="danger" data-revoke="' + esc(c.clientId) + '">Revoke</button></td></tr>'
      ).join('') : '<tr><td colspan="5" class="muted">No registered OAuth clients.</td></tr>';

      const jobs = d.jobs || [];
      const runningJobs = jobs.filter((j) => j.status === 'running').length;
      const jobsBadge = $('navJobsBadge');
      if (jobsBadge) {
        const badgeCount = runningJobs || jobs.length;
        jobsBadge.textContent = badgeCount;
        jobsBadge.style.display = badgeCount > 0 ? '' : 'none';
      }
      if ($('jobsCountPill')) $('jobsCountPill').textContent = runningJobs ? runningJobs + ' running' : jobs.length + ' job(s)';
      $('jobsBody').innerHTML = jobs.length ? jobs.map((j) =>
        '<tr><td class="mono">' + esc(j.id) + '</td><td class="mono muted">' + esc(j.workspace || '-') +
        '</td><td class="mono">' + esc(j.command) +
        '</td><td>' + esc(j.status) + '</td><td>' +
        (j.status === 'running'
          ? '<button class="danger" data-stop-job="' + esc(j.id) + '">Stop</button>'
          : '') +
        '</td></tr>'
      ).join('') : '<tr><td colspan="5" class="muted">No background jobs.</td></tr>';

      const lspActive = d.lspActive || [];
      if ($('lspCountPill')) $('lspCountPill').textContent = lspActive.length + ' active';
      if ($('lspBody')) {
        $('lspBody').innerHTML = lspActive.length ? lspActive.map((s) =>
          '<tr><td class="mono">' + esc(s.workspace) +
          '</td><td>' + esc(s.language) +
          '</td><td class="mono muted">' + esc(s.binary) +
          '</td><td class="muted">' + esc(fmtUptime(s.idleSec || 0)) +
          '</td></tr>'
        ).join('') : '<tr><td colspan="4" class="muted">No active LSP servers (enable LSP Diagnostics in Workspaces &amp; Security).</td></tr>';
      }

      function fmtBytes(n) {
        if (!n) return '-';
        if (n < 1024) return n + ' B';
        if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB';
        return (n / (1024 * 1024)).toFixed(2) + ' MB';
      }

      const calls = d.recentCalls || [];
      $('callsBody').innerHTML = calls.length ? calls.slice(0, 30).map((c) =>
        '<tr><td class="muted mono">' + esc(fmtTime(c.ts)) +
        '</td><td class="mono muted">' + esc(c.workspace || '-') +
        '</td><td class="mono">' + esc(c.tool) + '</td><td class="' +
        (c.ok ? 'ok' : 'fail') + '">' + (c.ok ? 'OK' : 'ERR') +
        '</td><td class="muted">' + esc(fmtDuration(c)) +
        '</td><td class="muted mono">' + esc(fmtBytes(c.respBytes)) +
        (c.truncated ? ' <span class="trunc-badge">TRUNC</span>' : '') +
        '</td><td class="muted mono">' +
        esc(c.detail || '') + '</td></tr>'
      ).join('') : '<tr><td colspan="7" class="muted">No tool calls yet.</td></tr>';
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

  function setRemoteAuthMsg(msg, isErr) {
    const el = $('remoteAuthMsg');
    if (!el) return;
    el.textContent = msg || '';
    el.className = isErr ? 'fail' : 'muted';
  }

  function b64uToBuf(s) {
    const pad = '='.repeat((4 - (s.length % 4)) % 4);
    const bin = atob((s + pad).replace(/-/g, '+').replace(/_/g, '/'));
    const out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out.buffer;
  }

  function bufToB64u(buf) {
    const bytes = new Uint8Array(buf);
    let bin = '';
    for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
    return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  }

  async function saveDashboardPassword(pw, btn) {
    setRemoteAuthMsg('');
    try {
      const r = await fetch('/api/dashboard-password', {
        method: 'POST',
        headers: hdrs(true),
        body: JSON.stringify(pw ? { password: pw } : { clear: true }),
      });
      const d = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(d.error || ('HTTP ' + r.status));
      if ($('dashPwInput')) $('dashPwInput').value = '';
      flashBtn(btn, pw ? 'Saved!' : 'Cleared!', 'saved');
      setRemoteAuthMsg(pw ? 'Dashboard password updated.' : 'Dashboard password cleared.');
      refresh();
    } catch (e) {
      flashBtn(btn, 'Error', 'error');
      setRemoteAuthMsg(e.message || 'Failed to update password.', true);
    }
  }

  async function registerPasskey(btn) {
    setRemoteAuthMsg('');
    if (!window.PublicKeyCredential || !navigator.credentials) {
      setRemoteAuthMsg('WebAuthn / Passkeys are not supported in this browser or context (HTTPS or localhost required).', true);
      return;
    }
    const name = ($('passkeyNameInput') ? $('passkeyNameInput').value : '').trim();
    try {
      const r1 = await fetch('/api/passkeys/register/begin', {
        method: 'POST',
        headers: hdrs(true),
      });
      const beginData = await r1.json().catch(() => ({}));
      if (!r1.ok || !beginData.options || !beginData.options.publicKey) {
        throw new Error(beginData.error || ('HTTP ' + r1.status));
      }

      const pk = beginData.options.publicKey;
      pk.challenge = b64uToBuf(pk.challenge);
      if (pk.user && pk.user.id) pk.user.id = b64uToBuf(pk.user.id);
      if (Array.isArray(pk.excludeCredentials)) {
        pk.excludeCredentials = pk.excludeCredentials.map((c) => Object.assign({}, c, { id: b64uToBuf(c.id) }));
      }

      const cred = await navigator.credentials.create({ publicKey: pk });
      if (!cred) throw new Error('Passkey creation cancelled.');

      const payload = {
        id: cred.id,
        rawId: bufToB64u(cred.rawId),
        type: cred.type,
        response: {
          attestationObject: bufToB64u(cred.response.attestationObject),
          clientDataJSON: bufToB64u(cred.response.clientDataJSON),
        },
      };
      if (cred.response.getTransports) {
        payload.response.transports = cred.response.getTransports();
      }

      const qs = 'challengeId=' + encodeURIComponent(beginData.challengeId) +
        (name ? '&name=' + encodeURIComponent(name) : '');
      const r2 = await fetch('/api/passkeys/register/finish?' + qs, {
        method: 'POST',
        headers: hdrs(true),
        body: JSON.stringify(payload),
      });
      const res = await r2.json().catch(() => ({}));
      if (!r2.ok) throw new Error(res.error || ('HTTP ' + r2.status));

      if ($('passkeyNameInput')) $('passkeyNameInput').value = '';
      flashBtn(btn, 'Added!', 'saved');
      setRemoteAuthMsg('Passkey registered.');
      refresh();
    } catch (e) {
      flashBtn(btn, 'Failed', 'error');
      setRemoteAuthMsg(e.message || 'Passkey registration failed.', true);
    }
  }

  async function removePasskey(id) {
    if (!id) return;
    setRemoteAuthMsg('');
    try {
      const r = await fetch('/api/passkeys/remove', {
        method: 'POST',
        headers: hdrs(true),
        body: JSON.stringify({ id }),
      });
      const d = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(d.error || ('HTTP ' + r.status));
      setRemoteAuthMsg('Passkey removed.');
      refresh();
    } catch (e) {
      setRemoteAuthMsg(e.message || 'Failed to remove passkey.', true);
    }
  }

  if ($('setDashPwBtn')) {
    $('setDashPwBtn').addEventListener('click', (e) => {
      const pw = ($('dashPwInput') ? $('dashPwInput').value : '');
      if (pw.length < 8) {
        setRemoteAuthMsg('Password must be at least 8 characters.', true);
        return;
      }
      saveDashboardPassword(pw, e.currentTarget);
    });
  }
  if ($('dashPwInput')) {
    $('dashPwInput').addEventListener('keydown', (e) => {
      if (e.key === 'Enter') {
        e.preventDefault();
        if ($('setDashPwBtn')) $('setDashPwBtn').click();
      }
    });
  }
  if ($('clearDashPwBtn')) {
    $('clearDashPwBtn').addEventListener('click', (e) => {
      if (!confirm('Clear the Dashboard Password? You can still sign in with Passkey or MCP token.')) return;
      saveDashboardPassword('', e.currentTarget);
    });
  }
  if ($('addPasskeyBtn')) {
    $('addPasskeyBtn').addEventListener('click', (e) => registerPasskey(e.currentTarget));
  }
  if ($('passkeyNameInput')) {
    $('passkeyNameInput').addEventListener('keydown', (e) => {
      if (e.key === 'Enter') {
        e.preventDefault();
        if ($('addPasskeyBtn')) $('addPasskeyBtn').click();
      }
    });
  }
  if ($('passkeyList')) {
    $('passkeyList').addEventListener('click', (e) => {
      const btn = e.target.closest('button[data-passkey-remove]');
      if (btn) removePasskey(btn.dataset.passkeyRemove);
    });
  }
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
})();
