import { testMailboxFilter } from './filter.js';
import { report, writes } from './mock.js';
import { el, check, tick } from './helpers.js';
import { testSettings } from './settings.js';
import { testPreview } from './imports.js';
import { testRegistration } from './registration.js';
import { testBatchLogin, testFirstLogin } from './reconnect.js';
import { testAutoMailbox } from './mailbox.js';

function testTheme() {
  const page = document.documentElement;
  const next = page.dataset.theme === 'dark' ? 'light' : 'dark';
  document.querySelector('.sidebar [data-theme-toggle]').click();
  check(page.dataset.theme === next && localStorage.getItem('capy-admin-theme') === next, '切换并记住主题');
  check(getComputedStyle(page).colorScheme === next, '完整样式已加载');
  const ids = [...document.querySelectorAll('[id]')].map(node => node.id);
  check(new Set(ids).size === ids.length, '页面中存在重复 ID');
}

async function testSessionReset() {
  el('mail-import-open').click();
  el('mail-addresses').value = 'persist@example.test--------12345678-abcd-1234-abcd-123456789012----fixture-token';
  el('mail-import-list').click();
  await tick();
  check(!el('mail-import-dialog').open, '退出前成功保存邮箱');
  document.querySelector('[data-tab="accounts"]').click();
  el('accounts-select-all').click();
  if (!el('accounts-body').querySelector('input:checked')) throw new Error('全选账号失败');
  el('logout').click();
  await tick();
  if (el('auth').hidden) throw new Error('未退出登录');
  check(!el('mail-account-list').childElementCount && !el('mail-status-filter').value, '退出登录后重置邮箱筛选');
  el('password').value = 'fixture';
  el('auth-submit').click();
  await tick();
  if (el('dashboard').hidden || el('accounts-select-all').checked) throw new Error('重新登录后未清空批量选择');
  el('mail-index-button').click();
  const list = el('mail-account-list');
  check(list.textContent.includes('persist@example.test') && !list.textContent.includes('batch-one@example.test'), '重新登录恢复已保存邮箱，不恢复已移除邮箱');
  list.querySelector('[aria-label="选择 persist@example.test"]').nextElementSibling.click();
  el('mail-info-button').click();
  check(!el('mail-connect-saved').hidden && !el('mailbox-test-fields-refreshToken').value &&
    !localStorage.getItem('capy-admin-mailbox-profiles'), '重新登录显示已保存授权入口，不回显令牌或保存本地副本');
}

try {
  localStorage.setItem('capy-admin-mailbox-profiles', JSON.stringify([
    {user: 'local@example.test', provider: 'auto', clientId: ''},
    {user: 'restored@example.test', provider: 'auto', clientId: ''},
  ]));
  await import('/admin/app.js');
  testTheme();
  await testSettings(writes);
  writes.length = 0;
  await testPreview(writes);
  await testRegistration(writes);
  await testBatchLogin(writes);
  await testMailboxFilter();
  await testSessionReset();
  await testFirstLogin(writes);
  await testAutoMailbox(writes);
  await report('/result', { method: 'POST', body: 'PASS' });
} catch (error) { await report('/result', { method: 'POST', body: error.message }); }
