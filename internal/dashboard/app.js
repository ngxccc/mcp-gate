(() => {
  'use strict';

  const meta = document.querySelector('meta[name="mcp-gate-admin"]');
  const ADMIN = meta ? meta.content : '';
  let reveal = false;
  let realMcpUrl = '';
  let tunCfgDirty = false;
  let allowlistDirty = false;

  const $ = (id) => document.getElementById(id);
  const THEME_KEY = 'mcp-gate-theme';
  const colorSchemeMedia = window.matchMedia('(prefers-color-scheme: dark)');

  function effectiveTheme() {
    const saved = document.documentElement.dataset.theme;
    if (saved === 'dark' || saved === 'light') return saved;
    return colorSchemeMedia.matches ? 'dark' : 'light';
  }

  function syncThemeBtn() {
    const btn = $('themeBtn');
    if (!btn) return;
    const mode = effectiveTheme();
    btn.textContent = mode === 'dark' ? 'Dark' : 'Light';
    btn.title = mode === 'dark' ? 'Switch to light theme' : 'Switch to dark theme';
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

  async function saveAllowlist(btn) {
    const targetBtn = btn || $('saveAllowlistBtn');
    const raw = $('allowlist').value;
    const list = raw.split(/[\n,]+/).map((s) => s.trim()).filter(Boolean);
    const orig = targetBtn ? (targetBtn.dataset.orig || targetBtn.textContent) : '';
    if (targetBtn) {
      targetBtn.dataset.orig = orig;
      targetBtn.disabled = true;
      targetBtn.textContent = 'Saving...';
    }
    try {
      const r = await fetch('/api/settings', {
        method: 'POST',
        headers: hdrs(true),
        body: JSON.stringify({ allowedCommands: list }),
      });
      if (!r.ok) {
        let msg = 'HTTP ' + r.status;
        try {
          const d = await r.json();
          if (d && d.error) msg = d.error;
        } catch (_) {}
        throw new Error(msg);
      }
      allowlistDirty = false;
      if ($('allowlistErr')) $('allowlistErr').textContent = '';
      flashBtn(targetBtn, 'Saved!', 'saved');
      tick();
    } catch (err) {
      if ($('allowlistErr')) {
        $('allowlistErr').textContent = err && err.message ? err.message : 'Failed to save allowlist';
      }
      flashBtn(targetBtn, 'Failed', 'error');
    } finally {
      if (targetBtn) targetBtn.disabled = false;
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
      $('statusText').textContent =
        'ONLINE v' + d.version +
        (d.readOnly ? ' · RO' : '') +
        (d.shellEnabled
          ? (d.allowRawShell ? ' · RAW SHELL' : ' · SHELL ALLOWLIST')
          : ' · SHELL OFF');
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

      $('togRO').checked = d.readOnly;
      $('togShell').checked = d.shellEnabled;
      if ($('togLSP')) $('togLSP').checked = !!d.lspEnabled;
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

      const al = $('allowlist');
      if (!allowlistDirty && document.activeElement !== al) {
        al.value = (d.allowedCommands || []).join(', ');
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
        '<button class="recent-btn" data-project="' + esc(p) + '"><span>' + esc(p) + '</span><span>+ ADD</span></button>'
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
      $('jobsCard').style.display = jobs.length ? 'block' : 'none';
      $('jobsBody').innerHTML = jobs.map((j) =>
        '<tr><td class="mono">' + esc(j.id) + '</td><td class="mono muted">' + esc(j.workspace || '-') +
        '</td><td class="mono">' + esc(j.command) +
        '</td><td>' + esc(j.status) + '</td><td>' +
        (j.status === 'running'
          ? '<button class="danger" data-stop-job="' + esc(j.id) + '">Stop</button>'
          : '') +
        '</td></tr>'
      ).join('');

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

  // Static event bindings
  $('themeBtn').addEventListener('click', toggleTheme);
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
  $('saveAllowlistBtn').addEventListener('click', (e) => saveAllowlist(e.currentTarget));
  $('allowlist').addEventListener('input', () => { allowlistDirty = true; });
  $('allowlist').addEventListener('keydown', (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
      e.preventDefault();
      saveAllowlist($('saveAllowlistBtn'));
    }
  });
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
  tick();
  setInterval(tick, 2000);
})();
