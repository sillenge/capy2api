import { testConsole } from './console.js';
import { testMailboxFilter } from './filter.js';
import { report, writes } from './mock.js';
import { el, check, tick } from './helpers.js';
import { testSettings } from './settings.js';
import { testGroups } from './groups.js';
import { testUsage } from './usage.js';
import { testPreview } from './imports.js';
import { testRegistration } from './registration.js';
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
  await tick();
  check(writes.at(-1).url === '/admin/api/mailbox-test' && writes.at(-1).body.mode === 'index' &&
    writes.at(-1).body.email === 'persist@example.test' && !('mailbox' in writes.at(-1).body) &&
    !('inboxId' in writes.at(-1).body), '重新登录后直接使用保存的令牌刷新邮箱');
  check(el('mailbox-test-fields-refreshToken').value === '' && el('mailbox-test-fields-password').value === '' &&
    !localStorage.getItem('capy-admin-mailbox-profiles'), '不回显令牌或保存本地副本');
}

try {
  localStorage.setItem('capy-admin-mailbox-profiles', JSON.stringify([
    {user: 'local@example.test', provider: 'auto', clientId: ''},
    {user: 'restored@example.test', provider: 'auto', clientId: ''},
  ]));
  await import('/admin/app.js');
  testTheme();
  await testConsole();
  await testSettings(writes);
  writes.length = 0;
  await testGroups(writes);
  const { refresh } = await import('/admin/js/overview.js');
  const firstRow = el('accounts-body').rows[0];
  await refresh();
  check(firstRow && firstRow === el('accounts-body').rows[0], '定时刷新应复用未变化的账号行');
  const heartbeat = [...el('accounts-body').querySelectorAll('button')].find(b => b.textContent === '心跳测试');
  check(heartbeat && !heartbeat.disabled, '就绪账号显示心跳测试按钮');
  heartbeat.click();
  await tick();
  check(writes.at(-1).url === '/admin/api/accounts/existing/heartbeat' && el('accounts-body').textContent.includes('手动测试：正常（42 ms）'), '指定账号手动心跳结果和耗时');
  writes.length = 0;
  await testPreview(writes);
  await testAutoMailbox(writes);
  await testRegistration(writes);
  await testSessionReset();
  await testMailboxFilter();
  await testUsage();
  await report('/result', { method: 'POST', body: 'PASS' });
} catch (error) { await report('/result', { method: 'POST', body: error.message }); }
