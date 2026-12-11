import { checkedMailboxes, mailIndexes, inbox, importAddresses, savedMailboxes } from './profiles.js';
import { $ } from '../ui.js';
import { state } from '../state.js';
import { api } from '../api.js';
import { syncBrowserMailboxes } from '../registration-account.js';
import { mailboxLabels, mailboxState, mailboxStatus } from './status.js';

let onSelectMailbox, onRetry;
export function bindMailboxList(select, retry) { onSelectMailbox = select; onRetry = retry; }

const statusFilter = $('mail-status-filter');
for (const [value, label] of Object.entries(mailboxLabels)) statusFilter.add(new Option(label, value));
const visibleKeys = new Set();
statusFilter.addEventListener('change', () => {
  checkedMailboxes.clear();
  $('mail-force').checked = false;
  renderMailboxList();
});

let removingMailboxes = false;
export function updateMailSelection() {
  const count = checkedMailboxes.size;
  const total = visibleKeys.size;
  const loggingIn = Boolean(inbox.batch);
  const locked = removingMailboxes || loggingIn;
  $('mail-checked-count').textContent = `${count}/${total}`;
  $('mail-all').checked = count > 0 && count === total;
  $('mail-all').indeterminate = count > 0 && count < total;
  const hasFailed = [...checkedMailboxes].some(key => mailIndexes.get(key)?.failure);
  $('mail-force-option').hidden = !hasFailed;
  $('mail-force').disabled = locked;
  if (!hasFailed) $('mail-force').checked = false;
  statusFilter.disabled = locked;
  $('mail-all').disabled = locked || !total;
  $('mail-login-checked').disabled = locked || !count || Boolean(inbox.controller && !inbox.connecting);
  $('mail-login-checked').hidden = loggingIn;
  $('mail-login-stop').hidden = !loggingIn;
  $('mail-remove-checked').disabled = locked || !count;
  $('mail-remove').disabled = locked;
  $('mail-import-open').disabled = locked || $('mail-import-list').disabled;
  $('mail-new').disabled = loggingIn;
}
$('mail-all').addEventListener('change', event => {
  checkedMailboxes.clear();
  if (event.target.checked) for (const key of visibleKeys) checkedMailboxes.add(key);
  renderMailboxList();
});

export function renderMailboxList() {
  visibleKeys.clear();
  const list = $('mail-account-list');
  const currentStatus = $('mail-current-status');
  const current = mailIndexes.get(inbox.selected);
  currentStatus.textContent = current ? mailboxStatus(inbox.selected, current).label : '';
  list.replaceChildren();
  $('mail-total').textContent = mailIndexes.size;
  for (const [key, box] of mailIndexes) {
    if (statusFilter.value && mailboxState(key, box) !== statusFilter.value) continue;
    visibleKeys.add(key);
    const item = document.createElement('button');
    item.type = 'button';
    item.className = key === inbox.selected ? 'nav-item active' : 'nav-item';
    item.setAttribute('aria-pressed', String(key === inbox.selected));
    item.textContent = box.user;
    const hint = document.createElement('small');
    const { label, detail } = mailboxStatus(key, box);
    const badge = document.createElement('span');
    badge.className = 'mail-auth-status';
    badge.textContent = label;
    hint.append(badge);
    if (detail) {
      if (box.failure || box.notice) {
        const reason = document.createElement('span');
        reason.className = box.failure ? 'failed' : 'notice';
        reason.textContent = detail;
        hint.append(reason);
      } else hint.append(` · ${detail}`);
    }
    item.append(hint);
    item.addEventListener('click', () => {
      if (key !== inbox.selected) onSelectMailbox(key);
    });
    const row = document.createElement('div');
    row.className = 'mail-choice';
    const check = document.createElement('input');
    check.type = 'checkbox';
    check.checked = checkedMailboxes.has(key);
    check.disabled = removingMailboxes || Boolean(inbox.batch);
    check.setAttribute('aria-label', `选择 ${box.user}`);
    check.addEventListener('change', () => {
      if (check.checked) checkedMailboxes.add(key);
      else checkedMailboxes.delete(key);
      updateMailSelection();
    });
    row.append(check, item);
    if (box.failure) {
      const retry = document.createElement('button');
      retry.type = 'button';
      retry.className = 'text-button mail-retry';
      retry.textContent = '重试登录';
      retry.setAttribute('aria-label', `重试登录 ${box.user}`);
      retry.disabled = removingMailboxes || Boolean(inbox.batch || inbox.controller);
      retry.addEventListener('click', () => onRetry(key));
      row.append(retry);
    }
    list.append(row);
  }
  for (const key of checkedMailboxes) if (!visibleKeys.has(key)) checkedMailboxes.delete(key);
  $('mail-filter-empty').hidden = !statusFilter.value || visibleKeys.size > 0;
  updateMailSelection();
  $('mail-current').hidden = !inbox.selected;
  $('mail-current-title').textContent = current?.user || '';
}

const mailImportDialog = $('mail-import-dialog');
const mailImportForm = $('mail-import-form');
function resetMailImport() {
  $('mail-import-error').textContent = '';
  mailImportForm.reset();
}
$('mail-import-open').addEventListener('click', () => {
  resetMailImport();
  mailImportDialog.showModal();
});
mailImportDialog.addEventListener('close', () => {
  if (!mailImportDialog.open) resetMailImport();
});

function mailImportLines() {
  const field = $('mail-addresses');
  if (field.value.length > 50000) {
    $('mail-import-error').textContent = '一次最多导入 50,000 个字符，原文已保留，请分批导入。';
    return;
  }
  return field.value.split(/\r?\n/);
}
mailImportForm.addEventListener('submit', async event => {
  event.preventDefault();
  const lines = mailImportLines();
  const submit = $('mail-import-list');
  if (!lines || submit.disabled) return;
  const session = state.csrf;
  submit.disabled = true;
  $('mail-addresses').readOnly = true;
  $('mail-import-error').textContent = '';
  updateMailSelection();
  try {
    const summary = await importAddresses(lines, session);
    if (!summary) return;
    const { firstKey, added, updated, duplicate, invalid } = summary;
    const result = `新增未连接邮箱 ${added}` + (updated ? ` · 更新令牌 ${updated}` : '') + ` · 重复 ${duplicate} · 无效 ${invalid}`;
    if (!firstKey) {
      $('mail-import-error').textContent = result + '。没有新增邮箱，请检查列表。';
      return;
    }
    $('mail-import-result').textContent = result;
    statusFilter.value = '';
    if (mailImportDialog.open) {
      mailImportForm.reset();
      mailImportDialog.close();
      onSelectMailbox(firstKey, 'info');
    } else renderMailboxList();
  } catch (error) {
    if (state.csrf === session) $('mail-import-error').textContent = '导入失败：' + error.message;
  } finally {
    submit.disabled = false;
    $('mail-addresses').readOnly = false;
    updateMailSelection();
  }
});
$('mail-new').addEventListener('click', () => onSelectMailbox('', 'info'));
$('mail-remove').addEventListener('click', () => removeMailboxes([inbox.selected]));
$('mail-remove-checked').addEventListener('click', () => {
  const keys = [...checkedMailboxes];
  if (keys.length && window.confirm(`将 ${keys.length} 个邮箱移出列表并删除已保存的令牌和当前连接？不会删除原邮箱中的邮件。`)) removeMailboxes(keys);
});

async function removeMailboxes(keys) {
  if (removingMailboxes || inbox.batch) return;
  const targets = keys.map(key => [key, mailIndexes.get(key)]).filter(([, box]) => box);
  if (!targets.length) return;
  const session = state.csrf;
  removingMailboxes = true;
  if (keys.includes(inbox.selected) && inbox.controller) $('mailbox-test-stop').click();
  renderMailboxList();
  try {
    await api('/mailbox-profiles/remove', {
      users: targets.map(([, box]) => box.user),
      inboxIds: targets.map(([, box]) => box.inboxId).filter(Boolean),
    });
    if (session !== state.csrf) return;
    let removed = 0;
    for (const [key, box] of targets) {
      savedMailboxes.delete(box.user.toLowerCase());
      if (mailIndexes.get(key) !== box) continue;
      mailIndexes.delete(key);
      checkedMailboxes.delete(key);
      removed++;
    }
    $('mail-import-result').textContent = `已移除 ${removed} · 未移除 ${keys.length - removed}`;
    if (inbox.selected && !mailIndexes.has(inbox.selected)) {
      if (state.tab === 'mail-index') onSelectMailbox(mailIndexes.keys().next().value || '');
      else inbox.selected = '';
    }
    syncBrowserMailboxes();
  } catch (error) {
    if (session === state.csrf) $('mail-import-result').textContent = '移除失败：' + error.message;
  } finally {
    removingMailboxes = false;
    renderMailboxList();
  }
}
