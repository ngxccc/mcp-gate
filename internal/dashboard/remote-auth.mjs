import { html, render, EmptyState } from './kit/ui.mjs';

let lastPublicUrl = '';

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

function isIPHostname(host) {
  const h = String(host || '').replace(/^\[|\]$/g, '');
  return /^\d{1,3}(\.\d{1,3}){3}$/.test(h) || h.includes(':');
}

function detectDeviceLabel() {
  const ua = navigator.userAgent || '';
  let browser = 'Browser';
  if (/Edg\//.test(ua)) browser = 'Edge';
  else if (/OPR\/|Opera/.test(ua)) browser = 'Opera';
  else if (/Firefox\//.test(ua)) browser = 'Firefox';
  else if (/Chrome\/|CriOS\//.test(ua)) browser = 'Chrome';
  else if (/Safari\//.test(ua)) browser = 'Safari';

  let os = '';
  if (/iPhone/.test(ua)) os = 'iPhone';
  else if (/iPad/.test(ua)) os = 'iPad';
  else if (/Android/.test(ua)) os = 'Android';
  else if (/Mac OS X|Macintosh/.test(ua)) os = 'macOS';
  else if (/Windows/.test(ua)) os = 'Windows';
  else if (/Linux/.test(ua)) os = 'Linux';

  return os ? `${browser} on ${os}` : browser;
}

export function renderRemoteAuth({ $, esc, fmtTime }, d) {
  lastPublicUrl = d.publicUrl || d.staticPublicUrl || '';
  if ($('pwStatusPill')) {
    $('pwStatusPill').textContent = d.hasDashboardPassword ? 'Password set' : 'Password not set';
    $('pwStatusPill').className = d.hasDashboardPassword ? 'pill ok' : 'pill';
  }
  if ($('clearDashPwBtn')) $('clearDashPwBtn').disabled = !d.hasDashboardPassword;
  const pks = Array.isArray(d.passkeys) ? d.passkeys : [];
  if ($('passkeyCountPill')) {
    $('passkeyCountPill').textContent = `${pks.length} passkey${pks.length === 1 ? '' : 's'}`;
  }
  if ($('passkeyList')) {
    const listEl = $('passkeyList');
    render(
      pks.length
        ? html`${pks.map(
            (pk) => html`
              <div class="ws-item" key=${pk.id}>
                <div class="ws-meta">
                  <span class="ws-badge">${pk.name || 'Passkey'}</span>
                  <span class="ws-path mono muted">${`Added ${fmtTime(pk.createdAt)}`}</span>
                </div>
                <button class="danger ws-rm-btn" data-passkey-remove=${pk.id}>Remove</button>
              </div>
            `,
          )}`
        : html`<${EmptyState} text="No passkeys registered yet." />`,
      listEl,
    );
  }
}

export function bindRemoteAuth({ $, hdrs, flashBtn, onUpdate }) {
  function setMsg(msg, isErr = false) {
    const el = $('remoteAuthMsg');
    if (!el) return;
    el.textContent = msg || '';
    el.className = isErr ? 'fail' : 'muted';
  }

  async function saveDashboardPassword(pw, btn) {
    setMsg('');
    try {
      const r = await fetch('/api/dashboard-password', {
        method: 'POST',
        headers: hdrs(true),
        body: JSON.stringify(pw ? { password: pw } : { clear: true }),
      });
      const d = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(d.error || `HTTP ${r.status}`);
      if ($('dashPwInput')) $('dashPwInput').value = '';
      flashBtn(btn, pw ? 'Saved!' : 'Cleared!', 'saved');
      setMsg(pw ? 'Dashboard password updated.' : 'Dashboard password cleared.');
      onUpdate();
    } catch (e) {
      flashBtn(btn, 'Error', 'error');
      setMsg(e.message || 'Failed to update password.', true);
    }
  }

  async function registerPasskey(btn) {
    setMsg('');
    if (isIPHostname(window.location.hostname)) {
      const target = lastPublicUrl
        ? `${lastPublicUrl.replace(/\/+$/, '')}/dashboard`
        : `${window.location.protocol}//localhost${window.location.port ? ':' + window.location.port : ''}/dashboard`;
      flashBtn(btn, 'Use Domain', 'error');
      setMsg(`Passkeys cannot be registered on an IP address (${window.location.hostname}). Open ${target} and click + Add Passkey there.`, true);
      return;
    }
    if (!window.PublicKeyCredential || !navigator.credentials) {
      setMsg('WebAuthn / Passkeys are not supported in this browser or context (HTTPS or localhost required).', true);
      return;
    }
    const name = detectDeviceLabel();
    try {
      const r1 = await fetch('/api/passkeys/register/begin', {
        method: 'POST',
        headers: hdrs(true),
      });
      const beginData = await r1.json().catch(() => ({}));
      if (!r1.ok || !beginData.options || !beginData.options.publicKey) {
        throw new Error(beginData.error || `HTTP ${r1.status}`);
      }

      const pk = beginData.options.publicKey;
      pk.challenge = b64uToBuf(pk.challenge);
      if (pk.user && pk.user.id) pk.user.id = b64uToBuf(pk.user.id);
      if (Array.isArray(pk.excludeCredentials)) {
        pk.excludeCredentials = pk.excludeCredentials.map((c) => ({ ...c, id: b64uToBuf(c.id) }));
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

      const qs = `challengeId=${encodeURIComponent(beginData.challengeId)}&name=${encodeURIComponent(name)}`;
      const r2 = await fetch(`/api/passkeys/register/finish?${qs}`, {
        method: 'POST',
        headers: hdrs(true),
        body: JSON.stringify(payload),
      });
      const res = await r2.json().catch(() => ({}));
      if (!r2.ok) throw new Error(res.error || `HTTP ${r2.status}`);

      flashBtn(btn, 'Added!', 'saved');
      setMsg(`Passkey registered (${name}).`);
      onUpdate();
    } catch (e) {
      flashBtn(btn, 'Failed', 'error');
      setMsg(e.message || 'Passkey registration failed.', true);
    }
  }

  async function removePasskey(id) {
    if (!id) return;
    setMsg('');
    try {
      const r = await fetch('/api/passkeys/remove', {
        method: 'POST',
        headers: hdrs(true),
        body: JSON.stringify({ id }),
      });
      const d = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(d.error || `HTTP ${r.status}`);
      setMsg('Passkey removed.');
      onUpdate();
    } catch (e) {
      setMsg(e.message || 'Failed to remove passkey.', true);
    }
  }

  if ($('setDashPwBtn')) {
    $('setDashPwBtn').addEventListener('click', (e) => {
      const pw = $('dashPwInput') ? $('dashPwInput').value : '';
      if (pw.length < 8) {
        setMsg('Password must be at least 8 characters.', true);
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
  if ($('passkeyList')) {
    $('passkeyList').addEventListener('click', (e) => {
      const btn = e.target.closest('button[data-passkey-remove]');
      if (btn) removePasskey(btn.dataset.passkeyRemove);
    });
  }
}
