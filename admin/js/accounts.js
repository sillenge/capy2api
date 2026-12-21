import { $, rowText, action, showError } from './ui.js';
import { filteredAccounts, accountStatus, renderAccountStatus } from './account-status.js';
import { state } from './state.js';
import { addBatchCheckbox, renderBatchControls } from './batch.js';
import { openKey } from './keys.js';
import { toggleAction } from './table-actions.js';
import { showJobHistory } from './job-history.js';
import { api } from './api.js';

async function openAccountLog(account) {
  if (!account.jobId) return;
  const known = state.jobs.find(job => job.id === account.jobId);
  if (known) return showJobHistory(known);
  try { showJobHistory(await api(`/jobs/${account.jobId}`)); } catch (error) { showError(error.message); }
}

function syncGroupOptions() {
  const filter = $('account-group-filter');
  const previousFilter = state.accountGroup;
  filter.replaceChildren(new Option('全部分组', 'all'), ...state.groups.map(group => new Option(group, group)));
  filter.value = state.groups.includes(previousFilter) ? previousFilter : 'all';
  state.accountGroup = filter.value;
  const move = $('accounts-move-group');
  const previousMove = move.value;
  move.replaceChildren(...state.groups.map(group => new Option(group, group)));
  move.value = state.groups.includes(previousMove) ? previousMove : state.defaultGroup;
}

export function renderAccounts(openAccount) {
  syncGroupOptions();
  $('accounts-body').replaceChildren();
  const visibleAccounts = filteredAccounts();
  $('accounts-summary').textContent = state.accounts.length ? `共 ${state.accounts.length} 个账号，当前显示 ${visibleAccounts.length} 个` : '';
  $('accounts-empty').hidden = Boolean(state.accounts.length);
  $('accounts-filter-empty').hidden = !state.accounts.length || Boolean(visibleAccounts.length);
  for (const account of visibleAccounts) {
    const row = $('accounts-body').insertRow();
    addBatchCheckbox(row, 'accounts', account);
    const saved = account.passwordSaved ? '已保存密码' : account.mailboxSaved ? '已保存凭据' : '';
    const emailCell = row.insertCell();
    rowText(emailCell, account.name, `${account.email} · 分组 ${account.group || state.defaultGroup}${saved ? ' · ' + saved : ''}`);
    if (account.jobId && account.lastLog) {
      const log = document.createElement('button');
      log.type = 'button';
      log.className = 'text-button account-log-preview';
      log.title = account.lastLog;
      log.textContent = `日志：${account.lastLog}`;
      log.addEventListener('click', () => openAccountLog(account));
      emailCell.append(log);
    }
    const cell = row.insertCell();
    const current = accountStatus(account);
    renderAccountStatus(cell, account, current);
    row.insertCell().textContent = `${account.active} / ${account.maxConcurrency}`;
    const actions = row.insertCell();
    actions.className = 'actions';
    const manageable = !['logging', 'failed', 'cancelled'].includes(current.key);
    if (manageable) action(actions, '生成密钥', () => openKey(account.id));
    if (current.key === 'logging') {
      const pending = document.createElement('span');
      pending.className = 'muted';
      pending.textContent = '登录处理中';
      actions.append(pending);
    } else {
      action(actions, '重新登录', () => openAccount(account.id));
    }
    if (manageable) toggleAction(actions, 'accounts', account);
  }
  renderBatchControls('accounts');
}
