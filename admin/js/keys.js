import { keys, directPool, modifyKeys } from './inventory.js';
import { $, rowText, status, action, toast, copy, syncRows } from './ui.js';
import { state, apiBase } from './state.js';
import { addBatchCheckbox, renderBatchControls } from './batch.js';
import { api } from './api.js';
import { refresh } from './overview.js';
import { toggleAction } from './table-actions.js';

// Aggregate once per overview, not once per key. An enabled key can still
// point to an empty group, or to a disabled/unavailable account.
function scopeCounts() {
  const groups = new Map();
  const bound = new Map();
  const direct = { total: state.native.accounts.length, ready: state.native.accounts.filter(a => a.enabled && a.healthy).length };
  for (const account of state.accounts) {
    const group = account.group || state.defaultGroup;
    const counts = groups.get(group) || { total: 0, ready: 0 };
    const ready = account.enabled && account.ready ? 1 : 0;
    counts.total++;
    counts.ready += ready;
    groups.set(group, counts);
    bound.set(account.id, { total: 1, ready });
  }
  return key => (key.direct ? direct : key.accountId ? bound.get(key.accountId) : groups.get(key.group)) || { total: 0, ready: 0 };
}

function groupOptions(counts) {
  return state.groups.map(group => {
    const { ready, total } = counts({ group });
    return new Option(`${group} · ${ready} / ${total} 个账号可用`, group);
  });
}

export function renderKeys() {
  const names = new Map(state.accounts.map(account => [account.id, account.name]));
  const items = keys();
  $('keys-empty').hidden = Boolean(items.length);
  const counts = scopeCounts();
  syncRows($('keys-body'), items, key => [names.get(key.accountId), counts(key)], (row, key) => {
    addBatchCheckbox(row, 'keys', key);
    rowText(row.insertCell(), key.name || key.id, key.key_masked || `${key.prefix || 'sk-capy-'}…`);
    const scope = row.insertCell();
    scope.textContent = key.direct ? 'Capy2api · 直连池' : key.accountId ? `${names.get(key.accountId) || key.accountId} · ${key.group}` : `共享号池 · ${key.group}`;
    if (key.models?.length) {
      const whitelist = document.createElement('div');
      whitelist.className = 'row-detail';
      whitelist.title = whitelist.textContent = key.models.join(', ');
      scope.append(whitelist);
    }
    const availability = row.insertCell();
    const { ready, total } = counts(key);
    if (!key.enabled) status(availability, '已停用', 'off');
    else if (!total) status(availability, key.direct ? '直连池无账号' : '分组无账号', 'wait');
    else if (!ready) status(availability, '暂无可用账号', 'wait');
    else status(availability, `已启用 · ${ready} / ${total} 可用`);
    const limits = row.insertCell();
    const limitButton = document.createElement('button');
    limitButton.type = 'button';
    limitButton.className = 'limit-trigger';
    limitButton.setAttribute('aria-label', `修改「${key.name || key.id}」的限额：最大并发 ${key.maxConcurrency}，每分钟 ${key.rpm} 次请求`);
    const concurrency = document.createElement('span');
    concurrency.className = 'limit-primary';
    concurrency.textContent = `${key.maxConcurrency || '不限'} 并发`;
    const rpm = document.createElement('span');
    rpm.className = 'limit-secondary';
    rpm.textContent = `${key.rpm || '不限'} 次 / 分钟`;
    limitButton.append(concurrency, rpm);
    limitButton.addEventListener('click', () => openLimits(key));
    limits.append(limitButton);
    const actions = row.insertCell();
    actions.className = 'actions';
    if (key.direct) {
      action(actions, '编辑', () => openLimits(key));
      action(actions, key.enabled ? '停用' : '启用', async () => {
        await modifyKeys([[key.name, { disabled: key.enabled }]]);
        await refresh();
      });
      action(actions, '删除', async () => {
        if (!confirm(`确定删除「${key.name}」？`)) return;
        await modifyKeys([[key.name, null]]);
        await refresh();
      }, true);
      return;
    }
    if (!key.accountId) action(actions, '更改分组', () => openGroupChange(key));
    if (key.canCopy) {
      action(actions, '查看 / 复制', async () => {
        const session = state.csrf;
        const result = await api(`/keys/${key.id}/secret`, {});
        if (state.csrf === session) showSecret(result.secret);
      });
    } else {
      const unavailable = document.createElement('span');
      unavailable.className = 'muted';
      unavailable.textContent = '无法找回';
      actions.append(unavailable);
    }
    action(actions, '删除', async () => {
      if (!window.confirm(`确定删除「${key.name || key.id}」？删除后该密钥会立即失效，客户端无法继续使用。如需新密钥，请删除后重新生成。`)) return;
      await api(`/keys/${key.id}/delete`, {});
      await refresh();
      toast('密钥已删除');
    }, true);
    toggleAction(actions, 'keys', key);
  });
  renderBatchControls('keys');
}

function openGroupChange(key) {
  const target = $('key-group-target');
  target.replaceChildren(new Option('请选择新分组', ''), ...groupOptions(scopeCounts()).filter(option => option.value !== key.group));
  $('key-group-current').textContent = `「${key.name}」当前分组：${key.group}`;
  $('key-group-error').textContent = target.length < 2 ? '请先在账号管理中添加其他分组。' : '';
  $('key-group-submit').disabled = target.length < 2;
  const dialog = $('key-group-dialog');
  $('key-group-form').onsubmit = async event => {
    event.preventDefault();
    const group = target.value;
    if (!group || $('key-group-submit').disabled) return;
    if (!scopeCounts()({ group }).ready && !confirm('目标分组暂无可用账号，仍要更改吗？')) return;
    const session = state.csrf;
    $('key-group-submit').disabled = true;
    try {
      await api(`/keys/${key.id}/group`, { from: key.group, group });
      if (state.csrf !== session) return;
      dialog.close();
      toast(`已改用分组 ${group}，客户端密钥不变`);
      await refresh();
    } catch (error) { $('key-group-error').textContent = error.message; }
    finally { $('key-group-submit').disabled = false; }
  };
  dialog.showModal();
}

export function openKey(accountId) {
  if (!state.capy2api && !state.accounts.length) { toast('请先添加一个账号'); return; }
  $('key-form').reset();
  $('key-error').textContent = '';
  $('key-account').replaceChildren();
  if (state.capy2api) $('key-account').add(new Option('Capy2api · 直连池', directPool));
  for (const account of state.accounts) {
    const option = document.createElement('option');
    option.value = account.id;
    option.textContent = `${account.name}${account.enabled ? '' : '（已停用）'}`;
    $('key-account').append(option);
  }
  const shared = document.createElement('option');
  shared.value = '';
  shared.textContent = '共享号池（按分组）';
  if (state.accounts.length) $('key-account').append(shared);
  const groupPicker = $('key-group');
  groupPicker.replaceChildren(...groupOptions(scopeCounts()));
  groupPicker.value = state.defaultGroup;
  const updateHelp = () => {
    const id = $('key-account').value;
    const direct = id === directPool;
    const { ready } = scopeCounts()({ direct, accountId: id, group: groupPicker.value });
    const help = direct ? '适用于全部直连账号。限额填 0 表示不限，密钥只在创建时显示。' : '只使用所选的分组或绑定账号，限额须大于 0。';
    $('scope-help').textContent = ready ? help : `当前范围没有可用账号，生成后暂时无法对话。${help}`;
  };
  groupPicker.onchange = updateHelp;
  const syncGroupPicker = () => {
    const account = state.accounts.find((item) => item.id === $('key-account').value);
    const direct = $('key-account').value === directPool;
    $('key-group-label').hidden = direct;
    $('native-secret-label').hidden = !direct;
    $('key-concurrency').min = $('key-rpm').min = direct ? '0' : '1';
    $('key-group').disabled = direct || Boolean(account);
    groupPicker.value = account?.group || state.defaultGroup;
    updateHelp();
  };
  $('key-account').onchange = syncGroupPicker;
  // 空值代表选择共享组，选择框仍须能提交。
  $('key-account').required = false;
  $('key-account').value = accountId || (state.capy2api && (state.native.accounts.length || !state.accounts.length) ? directPool : '');
  syncGroupPicker();
  $('key-dialog').showModal();
}

function openLimits(key) {
  state.editingKey = key;
  $('limit-models').value = (key.models || []).join(', ');
  $('replace-secret-label').hidden = !key.direct;
  $('limit-rpm').min = $('limit-concurrency').min = key.direct ? '0' : '1';
  $('limits-key-name').textContent = key.name || key.id;
  $('limit-concurrency').value = key.maxConcurrency;
  $('limit-rpm').value = key.rpm;
  $('limits-error').textContent = '';
  $('limits-dialog').showModal();
}

function showSecret(secret, direct = false) {
  if (!state.csrf) return;
  $('secret-hint').textContent = direct ? '直连密钥仅显示这一次，请立即复制并妥善保存。' : '请仅发给该密钥的使用者。需要时可以从密钥列表再次复制。';
  $('issued-secret').value = secret;
  $('copy-feedback').textContent = '';
  $('secret-dialog').showModal();
}
$('empty-add-key').addEventListener('click', () => openKey());
$('secret-dialog').addEventListener('close', () => { $('issued-secret').value = ''; });
function models(id) { return $(id).value.split(/[,，\s]+/).filter(Boolean); }
function generateSecret() {
  return 'sk-capy-' + Array.from(crypto.getRandomValues(new Uint8Array(24)), x => x.toString(16).padStart(2, '0')).join('');
}
$('key-dialog').addEventListener('close', () => { $('native-secret').value = ''; });
$('limits-dialog').addEventListener('close', () => { $('replace-secret').value = ''; });
$('key-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  $('key-submit').disabled = true;
  try {
    const session = state.csrf;
    if ($('key-account').value === directPool) {
      const key = $('native-secret').value.trim() || generateSecret();
      await modifyKeys([], { name: $('key-name').value.trim(), key, rpm: Number($('key-rpm').value),
        max_concurrent: Number($('key-concurrency').value), models: models('key-models') });
      if (session !== state.csrf) return;
      $('key-dialog').close();
      showSecret(key, true);
      await refresh();
      return;
    }
    const result = await api('/keys', {
      models: models('key-models'),
      name: $('key-name').value.trim(), accountId: $('key-account').value || null,
      group: $('key-group').value || null,
      maxConcurrency: Number($('key-concurrency').value), rpm: Number($('key-rpm').value),
    });
    if (session !== state.csrf) return;
    $('key-dialog').close();
    showSecret(result.secret);
    await refresh();
  } catch (error) { $('key-error').textContent = error.message; }
  finally { $('key-submit').disabled = false; }
});
$('limits-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  $('limits-submit').disabled = true;
  $('limits-error').textContent = '';
  try {
    const key = state.editingKey;
    const maxConcurrency = Number($('limit-concurrency').value);
    const rpm = Number($('limit-rpm').value);
    const allowed = models('limit-models');
    if (key.direct) {
      if (state.native.revision !== key.revision) throw new Error('密钥列表已变化，请重新打开');
      await modifyKeys([[key.name, { max_concurrent: maxConcurrency, rpm, models: allowed, key: $('replace-secret').value.trim() }]]);
    } else await api(`/keys/${key.id}/limits`, { maxConcurrency, rpm, models: allowed });
    $('limits-dialog').close();
    toast('密钥设置已保存');
    await refresh();
  } catch (error) { $('limits-error').textContent = error.message; }
  finally { $('limits-submit').disabled = false; }
});
$('copy-key').addEventListener('click', async () => {
  const field = $('issued-secret');
  $('copy-feedback').textContent = await copy(field.value, field) ? '密钥已复制' : '请选中密钥后手动复制';
});
$('copy-connection').addEventListener('click', async () => {
  const field = $('issued-secret');
  const info = `API 地址\n${apiBase}\n\nAPI 密钥\n${field.value}`;
  $('copy-feedback').textContent = await copy(info) ? '连接信息已复制' : '请分别复制客户端 API 基址和密钥';
});
