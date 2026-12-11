import { el, check, tick, checkMailboxStatus } from './helpers.js';
import { mailboxReplies, restoredInboxes } from './mock.js';

export async function testBatchLogin(writes) {
  el('mail-index-button').click();
  await tick();
  const start = el('mail-login-checked');
  const stop = el('mail-login-stop');
  const result = el('mail-import-result');
  const rows = el('mail-index-rows');
  const select = name => el('mail-account-list').querySelector(`[aria-label="选择 ${name}@example.test"]`);
  check(start.disabled && stop.hidden, '没有选中邮箱时不能批量登录');
  const force = el('mail-force');
  const retryOne = name => select(name).parentElement.querySelector('.mail-retry').click();
  const offline = () => new Response('{"type":"error","message":"模拟断线"}\n');
  select('pending').click();
  select('fresh').click();
  select('signup').click();
  select('fresh').nextElementSibling.click();
  const first = writes.length;
  el('mail-index-refresh').click();
  start.click();
  stop.click();
  checkMailboxStatus('🔵 连接中');
  await tick();
  checkMailboxStatus('🟢 已连接');
  check(writes.length === first + 1 && stop.hidden && !start.disabled && !el('mail-index').hidden,
    '等待期间停止批量登录不影响单个刷新，也不会打开下一个邮箱');
  restoredInboxes.push({ user: 'pending@example.test', host: 'imap.example.test', port: 993, inboxId: 'grant-pending@example.test' });
  mailboxReplies.push(() => {
    stop.click();
    return new Response('{"type":"error","message":"迟到响应"}\n');
  });
  start.click();
  await tick();
  check(select('pending').nextElementSibling.textContent.includes('⚪ 未连接') && stop.hidden,
    '找到可用连接但未完成刷新时停止，保留未连接状态');
  const initial = writes.length;
  mailboxReplies.push(offline);
  el('mail-index-refresh').click();
  checkMailboxStatus('🔵 连接中');
  start.click();
  check(!stop.hidden && result.textContent.includes('等待当前连接'), '批量登录不打断正在进行的连接');
  await tick();
  checkMailboxStatus('🔴 连接失败');
  check(writes.length === initial + 2 && writes.at(-1).body.inboxId === 'grant-pending@example.test' &&
    !writes.at(-1).body.mailbox && result.textContent.includes('成功 1 · 失败 0 · 跳过 2') &&
    el('mail-current-title').textContent === 'fresh@example.test', '未连接邮箱自动恢复，不打断当前视图或重试连接中的邮箱');
  restoredInboxes.length = 0;

  select('signup').nextElementSibling.click();
  mailboxReplies.push(offline);
  el('mail-index-refresh').click();
  await tick();
  select('fresh').nextElementSibling.click();
  checkMailboxStatus('🔴 连接失败');
  rows.querySelector('.text-button').click();
  el('mail-index-search').value = '会议';
  el('mail-index-filter').value = 'star';
  el('mail-index-filter').dispatchEvent(new Event('change'));
  const before = writes.length;
  start.click();
  check(writes.length === before && !el('mail-force-option').hidden && result.textContent.includes('跳过 3'), '失败邮箱默认保留原因、等待管理员选择重试');
  force.click();
  mailboxReplies.push(offline);
  start.click();
  start.click();
  checkMailboxStatus('🔵 连接中');
  check(!stop.hidden && el('mail-all').disabled && el('mail-remove-checked').disabled && el('mail-index-refresh').disabled &&
    result.textContent.includes('1/2'), '登录中显示进度并阻止重复操作');
  await tick();
  const sent = writes.slice(before);
  checkMailboxStatus('🔴 连接失败');
  check(sent.length === 2 && sent.every(({ url, body }, i) => url.endsWith('/mailbox-test') && body.mode === 'index' &&
    Object.keys(body).length === 2 && body.inboxId === `grant-${['fresh', 'signup'][i]}@example.test`), '只按已选授权刷新，不提交表单');
  check(result.textContent.includes('成功 1 · 失败 1 · 跳过 1') && select('fresh').nextElementSibling.textContent.includes('模拟断线') &&
    rows.textContent.includes('★ 会议通知'), '单项失败保留旧列表，继续登录空邮箱并汇总结果');
  check(!force.checked, '重试登录只对当次操作有效');
  retryOne('fresh');
  await tick();
  check(result.textContent.includes('成功 1 · 失败 0 · 跳过 0') && !start.disabled && stop.hidden && !el('mail-remove-checked').disabled &&
    !select('fresh').nextElementSibling.querySelector('.failed'), '重试成功后清除错误并解锁操作');
  check(el('mail-current-title').textContent === 'fresh@example.test' && el('mail-index-search').value === '会议' &&
    el('mail-index-filter').value === 'star' && rows.textContent.includes('★ 会议通知'), '保留当前邮箱、搜索、筛选和星标');

  const connected = writes.length;
  start.click();
  check(writes.length === connected && result.textContent.includes('跳过 3'), '全部已连接时不发请求');
  mailboxReplies.push(offline);
  el('mail-index-refresh').click();
  await tick();
  for (const exit of [stop, el('mail-info-button')]) {
    const count = writes.length;
    let request;
    mailboxReplies.push(signal => {
      request = signal;
      return new Response('{"type":"error","message":"迟到响应"}\n');
    });
    force.click();
    start.click();
    exit.click();
    await tick();
    checkMailboxStatus('🔴 连接失败');
    check(request.aborted && writes.length === count + 1 && !start.disabled && result.textContent.includes('已停止登录') &&
      !el('mail-account-list').textContent.includes('迟到响应'), '停止或离开当前视图中止队列，忽略过时响应');
  }
  el('mail-inbox-button').click();
  const expired = () => Response.json({ error: '邮箱授权已失效，请重新授权' }, { status: 409 });
  const retry = writes.length;
  mailboxReplies.push(expired);
  retryOne('fresh');
  await tick();
  checkMailboxStatus('⚪ 未连接');
  check(el('mail-index-refresh').hidden && !el('mail-index-config').hidden && !rows.children.length &&
    !select('fresh').nextElementSibling.querySelector('.failed'), '连接失效后清理旧邮件和错误标记');
  check(select('fresh').nextElementSibling.querySelector('.notice').textContent.includes('已失效'), '失效原因显示在对应邮箱下');
  check(writes.length === retry + 1 && !stop.hidden && !el('mail-login-prompt').hidden &&
    el('mailbox-test-email').value === 'fresh@example.test', '连接失效时直接提示登录，不重发过期连接');
  el('mailbox-test-fields-password').value = 'fixture-failure';
  el('mailbox-test-submit').click();
  await tick();
  checkMailboxStatus('🔴 连接失败');
  check(stop.hidden && result.textContent.includes('失败 1') && !el('mailbox-test-fields-password').value, '登录失败清空密码并计入汇总');
  select('signup').nextElementSibling.click();
  el('mail-inbox-button').click();
  mailboxReplies.push(expired);
  el('mail-index-refresh').click();
  await tick();
  checkMailboxStatus('⚪ 未连接');
  check(el('mail-index-refresh').hidden && !el('mail-index-config').hidden && el('mail-index-feedback').textContent.includes('未连接'),
    '手动刷新发现失效后显示未连接');
  restoredInboxes.push({ user: 'signup@example.test', host: 'imap.example.test', port: 993, inboxId: 'grant-signup@example.test' });
  force.click();
  start.click();
  await tick();
  check(select('signup').nextElementSibling.textContent.includes('🟢 已连接') && !el('mail-login-prompt').hidden,
    '先恢复可用授权，不受需要登录的邮箱阻塞');
  el('mail-login-skip').click();
  await tick();
  select('signup').nextElementSibling.click();
  el('mail-inbox-button').click();
  checkMailboxStatus('🟢 已连接');
  check(result.textContent.includes('成功 1 · 失败 0 · 跳过 2') && stop.hidden && !el('mail-index').hidden,
    '跳过未授权的邮箱时保留原状态');
  restoredInboxes.length = 0;
}

export async function testFirstLogin(writes) {
  const start = el('mail-login-checked');
  const stop = el('mail-login-stop');
  const select = name => el('mail-account-list').querySelector(`[aria-label="选择 ${name}@example.test"]`);
  el('mail-import-open').click();
  el('mail-addresses').value = 'other@example.test - gmail';
  el('mail-import-list').click();
  await tick();
  select('persist').click();
  select('other').click();
  const before = writes.length;
  start.click();
  await tick();
  check(!el('mail-login-prompt').hidden && !el('mail-connect-saved').hidden && writes.length === before &&
    el('mailbox-test-email').value === 'persist@example.test', '首次批量登录直接展示已保存授权入口');
  el('mail-connect-saved').click();
  await tick();
  check(writes.length === before + 1 && writes.at(-1).body.useSavedToken && !writes.at(-1).body.mailbox &&
    select('persist').nextElementSibling.textContent.includes('🟢 已连接'), '确认后使用保存的授权，不传递表单凭据');
  check(el('mailbox-test-email').value === 'other@example.test' && el('mail-connect-saved').hidden &&
    !el('mailbox-test-fields-clientId').value && el('mailbox-test-fields-user').readOnly,
    '自动切换到下一邮箱，清理上一邮箱的配置并锁定收信地址');
  const password = el('mailbox-test-fields-password');
  password.value = 'fixture';
  stop.click();
  check(!password.value && el('mail-login-prompt').hidden && !el('mailbox-test-fields-user').readOnly &&
    el('mail-import-result').textContent.includes('未完成 1'), '等待授权时停止，清空凭据并保留已登录的邮箱');
  start.click();
  await tick();
  let request;
  mailboxReplies.push(signal => {
    request = signal;
    return new Response('{"type":"error","message":"迟到响应"}\n');
  });
  password.value = 'fixture';
  el('mailbox-test-submit').click();
  check(el('mail-login-skip').disabled, '登录请求未完成时不能跳过');
  stop.click();
  await tick();
  checkMailboxStatus('⚪ 未连接');
  check(request.aborted && !password.value && !el('mailbox-test-error').textContent, '停止登录时取消请求并忽略迟到响应');
  start.click();
  await tick();
  password.value = 'fixture';
  el('mailbox-test-submit').click();
  await tick();
  checkMailboxStatus('🟢 已连接');
  check(!el('mail-index').hidden && el('mail-index-rows').textContent.includes('会议通知') &&
    el('mail-import-result').textContent.includes('成功 1 · 失败 0 · 跳过 1') && !password.value, '首次登录成功展示收件箱并跳过已连接邮箱');
}
