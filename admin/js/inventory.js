import { state } from './state.js';
import { api } from './api.js';
import { $, toast } from './ui.js';
import { refresh } from './overview.js';

// A colon cannot occur in a Proxy record ID. Keep original identifiers for
// actions, and don't accidentally add direct accounts to a managed group.
export const directPool = ':direct';
export function accounts() {
  return [...state.accounts, ...state.native.accounts.map(a => ({
    ...a, id: `direct:${a.uid}`, direct: true, group: directPool,
    name: a.name || a.email || a.uid, ready: a.enabled && a.healthy,
    active: a.in_flight, maxConcurrency: a.effective_limit || '∞', failScore: a.fails,
    heartbeat: a.healthy ? 'healthy' : 'unhealthy', error: a.last_error || a.warnings?.join(' · '),
  }))];
}
export function keys() {
  return [...state.keys, ...state.native.keys.map(k => ({
    ...k, id: `direct:${k.name}`, direct: true, enabled: !k.disabled, maxConcurrency: k.max_concurrent || 0,
    rpm: k.rpm || 0, revision: state.native.revision,
  }))];
}

export function directAction(uid, operation) {
  return api(`/gateway/accounts/${encodeURIComponent(uid)}/${operation}`, {});
}

// Capy2api saves the full list. Send no existing keys, and use optimistic
// concurrency so a stale dialog cannot restore a deleted key or drop a new one.
export async function modifyKeys(changes, create) {
  const specs = [];
  const pending = new Map(changes);
  for (const { name, rpm, max_concurrent, models, disabled } of state.native.keys) {
    const change = pending.get(name);
    pending.delete(name);
    if (change !== null) specs.push({ name, rpm, max_concurrent, models, disabled, ...change });
  }
  if (pending.size || !state.native.revision) throw new Error('密钥已变化，请刷新重试');
  if (create) specs.push(create);
  await api('/gateway/keys', { revision: state.native.revision, keys: specs });
}

export async function batchOperation(kind, records, operation) {
  const ids = records.filter(row => !row.direct).map(row => row.id);
  const session = state.csrf;
  const result = ids.length ? await api(`/${kind}/batch`, { action: operation, ids }) : { succeeded: [], failed: [] };
  const direct = records.filter(row => row.direct);
  if (!direct.length || session !== state.csrf) return result;
  if (kind === 'keys') {
    try {
      if (direct.some(k => k.revision !== state.native.revision)) throw new Error('密钥列表已变化，请刷新重试');
      await modifyKeys(direct.map(k => [k.name, operation === 'delete' ? null : { disabled: operation === 'disable' }]));
      result.succeeded.push(...direct.map(k => k.id));
    } catch (err) {
      for (const k of direct) result.failed.push({ id: k.id, message: err.message });
    }
  } else {
    for (const row of direct) {
      if (session !== state.csrf) break;
      try {
        if (operation === 'reconnect' && !row.enabled) throw new Error('请先启用账号');
        await directAction(row.uid, ({ delete: 'remove', reconnect: 'enable' })[operation] || operation);
        result.succeeded.push(row.id);
      } catch (err) { result.failed.push({ id: row.id, message: err.message }); }
    }
  }
  return result;
}

export async function probe(row) {
  if (!row.direct) return api(`/accounts/${row.id}/heartbeat`, {});
  const result = await directAction(row.uid, 'test');
  return { healthy: result.ok, elapsedMs: result.ms, message: result.ok ? result.device_warning : `${result.stage}：${result.error}` };
}

let challenge = '';
let loginAttempt = 0;
function methodChanged() {
  const method = $('direct-method').value;
  challenge = '';
  $('direct-error').textContent = '';
  $('direct-address').hidden = !['email', 'password'].includes(method);
  $('direct-email').disabled = $('direct-address').hidden;
  $('direct-email').required = !$('direct-address').hidden;
  $('direct-email').readOnly = false;
  $('direct-pwd').hidden = method !== 'password';
  $('direct-password').required = method === 'password';
  $('direct-otp').hidden = true;
  $('direct-code').required = false;
  $('direct-paste').hidden = method !== 'paste';
  $('direct-local').hidden = method !== 'local';
  $('direct-submit').textContent = ({ password: '登录并添加', email: '发送验证码', local: '本机导入', paste: '验证并添加' })[method];
}
export function openDirect(email = '') {
  loginAttempt++;
  $('direct-submit').disabled = $('direct-method').disabled = $('direct-fields').disabled = false;
  $('direct-form').reset();
  $('direct-email').value = email;
  methodChanged();
  $('direct-dialog').showModal();
}
$('direct-method').addEventListener('change', methodChanged);
$('direct-dialog').addEventListener('close', () => {
  if ($('direct-dialog').open) return;
  loginAttempt++;
  challenge = '';
  $('direct-form').reset();
  $('direct-error').textContent = '';
});
function directRequest(method) {
  const email = $('direct-email').value.trim();
  switch (method) {
    case 'password': return ['login/password', { email, password: $('direct-password').value }];
    case 'email': return challenge ? ['login/verify', { login_id: challenge, code: $('direct-code').value.trim() }] : ['login/start', { email }];
    case 'local': return ['accounts/import', { profile_dir: $('direct-path').value.trim() }];
    case 'paste': {
      let base;
      try { base = JSON.parse($('direct-json').value.trim() || '{}'); } catch { throw new Error('请输入有效的 JSON'); }
      return ['accounts/add', { uid: base.uid, org_ids: base.org_ids,
        session_id: $('direct-session').value.trim() || base.session_id,
        client_jwt: $('direct-client').value.trim() || base.client_jwt,
        device_id: $('direct-device').value.trim() || base.device_id }];
    }
  }
}
$('direct-form').addEventListener('submit', async event => {
  event.preventDefault();
  const session = state.csrf;
  const attempt = ++loginAttempt;
  const method = $('direct-method');
  const dialog = $('direct-dialog');
  $('direct-submit').disabled = method.disabled = $('direct-fields').disabled = true;
  $('direct-error').textContent = '';
  try {
    const [path, body] = directRequest(method.value);
    const result = await api(`/gateway/${path}`, body);
    if (session !== state.csrf || attempt !== loginAttempt || !dialog.open) return;
    if (path === 'login/start') {
      challenge = result.login_id;
      $('direct-otp').hidden = false;
      $('direct-code').required = $('direct-email').readOnly = true;
      $('direct-submit').textContent = '验证并添加';
      toast(result.hint || '验证码已发送');
    } else {
      dialog.close();
      toast(result.warnings?.join(' · ') || '直连账号已添加');
      await refresh();
    }
  } catch (err) {
    if (dialog.open && session === state.csrf && attempt === loginAttempt) $('direct-error').textContent = err.message;
  } finally {
    if (attempt === loginAttempt) {
      $('direct-submit').disabled = method.disabled = $('direct-fields').disabled = false;
      if (challenge) $('direct-code').focus();
    }
  }
});
