import { $, rowText, status, action, toast, copy, syncRows } from './ui.js';
import { state, apiBase } from './state.js';
import { addBatchCheckbox, renderBatchControls } from './batch.js';
import { api } from './api.js';
import { refresh } from './overview.js';
import { toggleAction } from './table-actions.js';

export function renderKeys() {
  const names = new Map(state.accounts.map(account => [account.id, account.name]));
  $('keys-empty').hidden = Boolean(state.keys.length);
  syncRows($('keys-body'), state.keys, key => names.get(key.accountId), (row, key) => {
    addBatchCheckbox(row, 'keys', key);
    rowText(row.insertCell(), key.name || key.id, `${key.prefix || 'sk-capy-'}…`);
    row.insertCell().textContent = key.accountId ? `${names.get(key.accountId) || key.accountId} · ${key.group}` : `共享号池 · ${key.group}`;
    status(row.insertCell(), key.enabled ? '已启用' : '已停用', key.enabled ? '' : 'off');
    const limits = row.insertCell();
    const limitButton = document.createElement('button');
    limitButton.type = 'button';
    limitButton.className = 'limit-trigger';
    limitButton.setAttribute('aria-label', `修改「${key.name || key.id}」的限额：最大并发 ${key.maxConcurrency}，每分钟 ${key.rpm} 次请求`);
    const concurrency = document.createElement('span');
    concurrency.className = 'limit-primary';
    concurrency.textContent = `${key.maxConcurrency} 并发`;
    const rpm = document.createElement('span');
    rpm.className = 'limit-secondary';
    rpm.textContent = `${key.rpm} 次 / 分钟`;
    limitButton.append(concurrency, rpm);
    limitButton.addEventListener('click', () => openLimits(key));
    limits.append(limitButton);
    const actions = row.insertCell();
    actions.className = 'actions';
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

export function openKey(accountId) {
  if (!state.accounts.length) { toast('请先添加一个账号'); return; }
  $('key-form').reset();
  $('key-error').textContent = '';
  $('key-account').replaceChildren();
  for (const account of state.accounts) {
    const option = document.createElement('option');
    option.value = account.id;
    option.textContent = `${account.name}${account.enabled ? '' : '（已停用）'}`;
    $('key-account').append(option);
  }
  const shared = document.createElement('option');
  shared.value = '';
  shared.textContent = '共享号池（按分组）';
  $('key-account').append(shared);
  const groupPicker = $('key-group');
  groupPicker.replaceChildren(...state.groups.map((name) => new Option(name, name)));
  groupPicker.value = state.defaultGroup;
  const syncGroupPicker = () => {
    const account = state.accounts.find((item) => item.id === $('key-account').value);
    $('key-group').disabled = Boolean(account);
    groupPicker.value = account?.group || state.defaultGroup;
  };
  $('key-account').onchange = syncGroupPicker;
  // 空值代表选择共享组，选择框仍须能提交。
  $('key-account').required = false;
  $('key-account').value = accountId || '';
  syncGroupPicker();
  $('key-dialog').showModal();
}

function openLimits(key) {
  state.editingKey = key.id;
  $('limits-key-name').textContent = key.name || key.id;
  $('limit-concurrency').value = key.maxConcurrency;
  $('limit-rpm').value = key.rpm;
  $('limits-error').textContent = '';
  $('limits-dialog').showModal();
}

function showSecret(secret) {
  if (!state.csrf) return;
  $('issued-secret').value = secret;
  $('copy-feedback').textContent = '';
  $('secret-dialog').showModal();
}
$('empty-add-key').addEventListener('click', () => openKey());
$('secret-dialog').addEventListener('close', () => { $('issued-secret').value = ''; });
$('key-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  $('key-submit').disabled = true;
  try {
    const result = await api('/keys', {
      name: $('key-name').value.trim(), accountId: $('key-account').value || null,
      group: $('key-group').value || null,
      maxConcurrency: Number($('key-concurrency').value), rpm: Number($('key-rpm').value),
    });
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
    await api(`/keys/${state.editingKey}/limits`, {
      maxConcurrency: Number($('limit-concurrency').value), rpm: Number($('limit-rpm').value),
    });
    $('limits-dialog').close();
    toast('限额已保存，密钥不变');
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
  $('copy-feedback').textContent = await copy(info) ? '连接信息已复制' : '请分别复制统一 API 地址和密钥';
});
