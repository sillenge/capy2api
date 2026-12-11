import { $, rowText, action } from './ui.js';
import { filteredAccounts, accountStatus, renderAccountStatus } from './account-status.js';
import { state } from './state.js';
import { addBatchCheckbox, renderBatchControls } from './batch.js';
import { openKey } from './keys.js';
import { toggleAction } from './table-actions.js';

export function renderAccounts(openAccount) {
  $('accounts-body').replaceChildren();
  const visibleAccounts = filteredAccounts();
  $('accounts-summary').textContent = state.accounts.length ? `共 ${state.accounts.length} 个账号，当前显示 ${visibleAccounts.length} 个` : '';
  $('accounts-empty').hidden = Boolean(state.accounts.length);
  $('accounts-filter-empty').hidden = !state.accounts.length || Boolean(visibleAccounts.length);
  for (const account of visibleAccounts) {
    const row = $('accounts-body').insertRow();
    addBatchCheckbox(row, 'accounts', account);
    rowText(row.insertCell(), account.name, `${account.email}${account.mailboxSaved ? ' · 已保存邮箱授权' : ''}`);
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
