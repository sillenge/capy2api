import { el, check, tick, checkMailboxStatus } from './helpers.js';
import { mailboxReplies } from './mock.js';

export async function testAutoMailbox(writes) {
  const tab = name => document.querySelector(`[data-tab="${name}"]`).click();
  const reenter = () => { tab('accounts'); tab('mail-index'); };
  const rows = el('mail-index-rows');
  const feedback = el('mail-index-feedback');
  const email = 'auto@example.test';
  const select = address => el('mail-account-list').querySelector(`[aria-label="选择 ${address}"]`).nextElementSibling.click();
  tab('mail-index');
  await tick();
  el('mail-import-open').click();
  el('mail-addresses').value = `${email}--------12345678-abcd-1234-abcd-123456789012----fixture-token\nmanual@example.test`;
  el('mail-import-list').click();
  await tick();
  const order = () => [...el('mail-account-list').querySelectorAll('input')].map(input => input.getAttribute('aria-label')).join(',');
  const importedOrder = order();

  checkMailboxStatus('🟢 已读取');
  check(rows.textContent.includes('会议通知'), '导入带令牌的 Outlook 邮箱后直接读取收件箱');
  const login = writes.at(-1);
  check(login.url === '/admin/api/mailbox-test' && login.body.mode === 'index' && login.body.email === email &&
    Object.keys(login.body).length === 2 && !('mailbox' in login.body) && !('inboxId' in login.body),
    '收件箱只用邮箱地址和服务端保存的令牌，不提交凭据或授权 ID');
  check(login.url && el('mail-index').hidden === false && el('mailbox-test-form').hidden, '导入后直接进入收件箱视图');

  const count = writes.length;
  reenter();
  checkMailboxStatus('🔵 读取中');
  await tick();
  checkMailboxStatus('🟢 已读取');
  check(writes.length === count + 1 && writes.at(-1).body.mode === 'index' && writes.at(-1).body.email === email &&
    order() === importedOrder, '再次进入直接刷新当前邮箱，顺序保持不变');

  mailboxReplies.push(() => new Response('{"type":"error","message":"模拟刷新失败"}\n'));
  reenter();
  await tick();
  checkMailboxStatus('🔴 读取失败');
  check(!feedback.hidden && feedback.textContent === '模拟刷新失败' && rows.textContent.includes('会议通知') &&
    !el('mail-index-refresh').disabled, '刷新失败保留已有邮件，并且可以手动重试');

  const listed = () => Array.from(el('browser-account-source').options).some(option => option.value === email);
  check(listed(), '刷新失败的已保存令牌邮箱仍可用于注册测试');
  el('mail-index-refresh').click();
  await tick();
  checkMailboxStatus('🟢 已读取');
  check(listed() && order() === importedOrder, '手动刷新成功后邮箱选项和顺序保持不变');

  select('manual@example.test');
  const beforeManual = writes.length;
  await tick();
  checkMailboxStatus('⚪ 未保存令牌');
  check(writes.length === beforeManual && el('mail-index-refresh').hidden && el('mailbox-test-form').hidden,
    '没有保存令牌的邮箱不发请求，也不显示授权登录表单');
}
