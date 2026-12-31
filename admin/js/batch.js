import { keys, batchOperation } from './inventory.js';
import { filteredAccounts } from './account-status.js';
import { state } from './state.js';
import { $ } from './ui.js';
import { api } from './api.js';
import { refresh } from './overview.js';

const batches = {
  accounts: { selected: new Set(), busy: false },
  keys: { selected: new Set(), busy: false },
};

function batchRows(kind) {
  return kind === 'accounts' ? filteredAccounts() : keys();
}

export function renderBatchControls(kind) {
  const { selected, busy } = batches[kind];
  const boxes = [...$(`${kind}-body`).querySelectorAll('input[data-record-id]')];
  // Only items still shown in the table can be affected by a batch action.
  const visible = new Set(boxes.map((box) => box.dataset.recordId));
  for (const id of selected) if (!visible.has(id)) selected.delete(id);
  for (const box of boxes) {
    box.checked = selected.has(box.dataset.recordId);
    box.disabled = busy;
  }
  const all = $(`${kind}-select-all`);
  all.checked = boxes.length > 0 && selected.size === boxes.length;
  all.indeterminate = selected.size > 0 && !all.checked;
  all.disabled = busy || !boxes.length;
  $(`${kind}-selected`).textContent = `已选 ${selected.size} 项`;
  for (const button of document.querySelectorAll(`[data-batch="${kind}"]`)) button.disabled = busy || !selected.size;
  if (kind === 'accounts') {
    const target = $('accounts-move-group');
    $('accounts-move').disabled = busy || !selected.size || !target.value || [...selected].some(id => id.startsWith('direct:'));
    $('accounts-select-group').disabled = busy || !batchRows('accounts').length;
  }
}

export function addBatchCheckbox(row, kind, record) {
  const cell = row.insertCell();
  cell.className = 'select-cell';
  const box = document.createElement('input');
  box.type = 'checkbox';
  box.dataset.recordId = record.id;
  box.setAttribute('aria-label', `选择 ${record.name || record.id}`);
  box.addEventListener('change', () => {
    const selected = batches[kind].selected;
    if (box.checked) selected.add(record.id);
    else selected.delete(record.id);
    renderBatchControls(kind);
  });
  cell.append(box);
}

async function runBatch(kind, operation) {
  const batch = batches[kind];
  const records = batchRows(kind).filter((row) => batch.selected.has(row.id));
  if (batch.busy || !records.length) return;
  if (operation === 'delete') {
    const impact = kind === 'accounts'
      ? '账号的本地凭据和数据将被删除，绑定的密钥会一并撤销；共享密钥不受影响。'
      : '密钥将立即失效，且无法恢复。';
    if (!window.confirm(`确定删除选中的 ${records.length} 项？${impact}`)) return;
  }
  if (operation === 'reconnect' && !window.confirm(`确定重连选中的 ${records.length} 个账号？重连会中断这些账号正在处理的请求，不会重新登录。`)) return;

  const session = state.csrf;
  const message = $(`${kind}-batch-result`);
  const names = new Map(records.map((row) => [row.id, row.name || row.id]));
  batch.busy = true;
  renderBatchControls(kind);
  message.textContent = '正在提交批量操作…';
  try {
    const result = await batchOperation(kind, records, operation);
    if (state.csrf !== session) return;
    for (const id of result.succeeded) batch.selected.delete(id);
    const labels = { enable: '已启用', disable: '已停用', delete: '已删除', reconnect: '已提交重连' };
    const summary = [`${labels[operation]} ${result.succeeded.length} 项，未完成 ${result.failed.length} 项。`];
    if (result.revokedKeys) summary.push(`同时撤销 ${result.revokedKeys} 把绑定密钥。`);
    for (const issue of [...result.failed, ...(result.warnings || [])]) summary.push(`${names.get(issue.id)}：${issue.message}`);
    message.textContent = summary.join('\n');
    await refresh();
  } catch (error) {
    if (state.csrf === session) message.textContent = error.message;
  } finally {
    batch.busy = false;
    renderBatchControls(kind);
  }
}
for (const kind of Object.keys(batches)) {
  $(`${kind}-select-all`).addEventListener('change', (event) => {
    const selection = batches[kind].selected;
    selection.clear();
    if (event.target.checked) for (const row of batchRows(kind)) selection.add(row.id);
    renderBatchControls(kind);
  });
}
for (const button of document.querySelectorAll('[data-batch]')) {
  button.addEventListener('click', () => runBatch(button.dataset.batch, button.dataset.action));
}
$('accounts-select-group').addEventListener('click', () => {
  // Selecting a group ignores the status filter so the whole group is selected.
  if (state.accountFilter !== 'all') {
    state.accountFilter = 'all';
    const status = $('account-status-filter');
    status.value = 'all';
    status.dispatchEvent(new Event('change'));
  }
  const selection = batches.accounts.selected;
  for (const row of batchRows('accounts')) selection.add(row.id);
  renderBatchControls('accounts');
});
$('accounts-move').addEventListener('click', async () => {
  const batch = batches.accounts;
  const group = $('accounts-move-group').value;
  const records = batchRows('accounts').filter((row) => batch.selected.has(row.id));
  if (batch.busy || !records.length || !group) return;
  const moved = new Set(records.map(row => row.id));
  const sources = new Set(records.map(row => row.group));
  const remaining = new Set(state.accounts.filter(a => !moved.has(a.id)).map(a => a.group));
  const stranded = state.keys.filter(k => k.enabled && !k.accountId && k.group !== group &&
    !remaining.has(k.group) && sources.has(k.group));
  if (stranded.length && !confirm(`移动后将有 ${stranded.length} 把共享密钥所在分组没有账号，暂时无法对话。共享密钥不会自动跟随，可在「访问密钥」中更改分组。继续移动吗？`)) return;
  const session = state.csrf;
  const message = $('accounts-batch-result');
  batch.busy = true;
  renderBatchControls('accounts');
  message.textContent = '正在移动账号…';
  try {
    const result = await api('/accounts/move', { ids: records.map((row) => row.id), group });
    if (state.csrf !== session) return;
    batch.selected.clear();
    message.textContent = `已将 ${result.moved} 个账号移动到「${group}」。`;
    await refresh();
  } catch (error) {
    if (state.csrf === session) message.textContent = error.message;
  } finally {
    batch.busy = false;
    renderBatchControls('accounts');
  }
});

export function resetBatches() {
  for (const kind of Object.keys(batches)) {
    batches[kind].selected.clear();
    $(`${kind}-batch-result`).textContent = '';
  }
}
