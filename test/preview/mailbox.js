import { el, check, tick, checkMailboxStatus } from './helpers.js';
import { mailboxReplies, inboxListReplies } from './mock.js';

export async function testAutoMailbox(writes) {
  const tab = name => document.querySelector(`[data-tab="${name}"]`).click();
  const reenter = () => { tab('accounts'); tab('mail-index'); };
  const rows = el('mail-index-rows');
  const feedback = el('mail-index-feedback');
  const email = 'auto@example.test';
  const select = address => el('mail-account-list').querySelector(`[aria-label="选择 ${address}"]`).nextElementSibling.click();
  el('mail-import-open').click();
  el('mail-addresses').value = `${email}--------12345678-abcd-1234-abcd-123456789012----fixture-token\nmanual@example.test`;
  el('mail-import-list').click();
  await tick();

  const start = writes.length;
  reenter();
  tab('mail-index');
  checkMailboxStatus('🔵 连接中');
  check(!feedback.hidden && feedback.textContent.includes('正在登录') && el('mailbox-test-form').hidden,
    '进入邮箱选项卡立即开始登录，不弹出表单');
  await tick();
  checkMailboxStatus('🟢 已连接');
  const savedLogin = { email, mode: 'index', remember: true, useSavedToken: true };
  check(writes.length === start + 1 && Object.entries(savedLogin).every(([key, value]) => writes.at(-1).body[key] === value) &&
    Object.keys(writes.at(-1).body).length === 4 && rows.textContent.includes('会议通知') && feedback.hidden,
    '只用服务端保存的授权登录当前邮箱并刷新，重复点击当前选项卡不请求');

  const count = writes.length;
  reenter();
  checkMailboxStatus('🔵 连接中');
  await tick();
  checkMailboxStatus('🟢 已连接');
  check(writes.length === count + 1 && writes.at(-1).body.inboxId === 'grant-' + email &&
    Object.keys(writes.at(-1).body).length === 2, '下次进入仅使用现有会话授权刷新');

  const expired = () => Response.json({ error: '邮箱授权已失效' }, { status: 409 });
  let signal, finish;
  const beforeCancel = writes.length;
  mailboxReplies.push(request => {
    signal = request;
    return new Promise(resolve => { finish = resolve; });
  });
  reenter();
  tab('accounts');
  finish(expired());
  await tick();
  check(signal.aborted && writes.length === beforeCancel + 1, '离开邮箱页会取消自动刷新，不因迟到的失效响应继续登录');

  const beforeFallback = writes.length;
  mailboxReplies.push(expired);
  tab('mail-index');
  await tick();
  checkMailboxStatus('🟢 已连接');
  check(writes.length === beforeFallback + 2 && writes.at(-2).body.inboxId === 'grant-' + email &&
    writes.at(-1).body.email === email && writes.at(-1).body.useSavedToken && rows.textContent.includes('会议通知'),
    '会话授权失效时用同一邮箱的已保存令牌恢复并刷新');

  mailboxReplies.push(() => new Response('{"type":"error","message":"模拟刷新失败"}\n'));
  reenter();
  await tick();
  checkMailboxStatus('🔴 连接失败');
  check(!feedback.hidden && feedback.textContent === '模拟刷新失败' && rows.textContent.includes('会议通知') &&
    !el('mail-index-refresh').disabled, '自动刷新失败保留已有邮件，并且可以手动重试');

  const listed = () => Array.from(el('browser-account-source').options).some(option => option.value === email);
  check(!listed(), '刷新失败的邮箱不出现在注册测试列表');
  el('mail-index-refresh').click();
  await tick();
  check(listed(), '手动刷新成功后恢复注册测试邮箱选项');

  select('manual@example.test');
  const beforeManual = writes.length;
  reenter();
  await tick();
  checkMailboxStatus('⚪ 未连接');
  check(writes.length === beforeManual && !el('mail-index-config').hidden && el('mailbox-test-form').hidden,
    '没有已保存授权的邮箱不发送请求，保留手动配置入口');

  // Leave only token-bearing profiles ahead of the newly imported address on reload.
  for (const address of ['Existing@example.test', 'pending@example.test']) {
    select(address);
    el('mail-remove').click();
    await tick();
  }
  el('logout').click();
  await tick();
  let restore;
  inboxListReplies.push(() => new Promise(resolve => {
    restore = () => resolve({ ok: true, json: () => [] });
  }));
  el('password').value = 'fixture';
  el('auth-submit').click();
  await tick();
  const beforeRestore = writes.length;
  tab('mail-index');
  check(writes.length === beforeRestore, '进入邮箱页时等待服务端恢复邮箱列表');
  restore();
  await tick();
  check(writes.length === beforeRestore + 1 && writes.at(-1).body.email === 'persist@example.test' &&
    writes.at(-1).body.useSavedToken && rows.textContent.includes('会议通知'), '列表恢复后自动登录并刷新默认邮箱');
  checkMailboxStatus('🟢 已连接');
}
