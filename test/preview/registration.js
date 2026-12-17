import { el, check, tick, checkMailboxStatus } from './helpers.js';

export async function testRegistration(writes) {
  const tab = name => document.querySelector(`[data-tab="${name}"]`).click();
  const openImport = async text => {
    el('mail-import-open').click();
    el('mail-addresses').value = text;
    el('mail-import-list').click();
    await tick();
  };
  const selectProfile = address => el('mail-account-list').querySelector(`[aria-label="选择 ${address}"]`).nextElementSibling.click();
  tab('mail-index');
  check(el('mail-account-list').textContent.includes('auto@example.test') && el('mail-account-list').textContent.includes('manual@example.test'),
    '恢复已保存邮箱列表');
  check([...el('mail-views').children].map(node => node.textContent).join(',') === '收件箱,接码测试', '移除邮箱信息授权入口');
  check(!el('mail-login-checked') && !el('mail-login-stop') && !el('mail-force') && !el('mail-connect-saved'),
    '移除逐个授权和批量登录控件');
  const checkbox = el('mail-all').getBoundingClientRect();
  const counter = el('mail-checked-count').getBoundingClientRect();
  check(el('mail-checked-count').textContent.startsWith('0/') && checkbox.right < counter.left &&
    Math.abs(checkbox.y + checkbox.height / 2 - counter.y - counter.height / 2) < 1, '全选复选框、文字与计数在同一行居中对齐');

  const mockClient = '9e5f94bc-e8a4-4e73-b8be-63364c29d753';
  const listKey = 'capy-admin-mailbox-profiles';
  const dialog = el('mail-import-dialog');
  const addresses = el('mail-addresses');
  const mailboxList = el('mail-account-list');
  const beforeImport = writes.length;
  el('mail-import-open').click();
  addresses.value = `batch-one@example.test----secret-one----${mockClient}----token-one\nbatch-two@example.test----secret-two----${mockClient}----token-two`;
  const importClosed = new Promise(resolve => dialog.addEventListener('close', resolve, { once: true }));
  el('mail-import-list').click();
  await importClosed;
  await tick();
  check(!dialog.open && !addresses.value && mailboxList.textContent.includes('batch-one@example.test') &&
    mailboxList.textContent.includes('batch-two@example.test'), '批量导入带令牌的 Outlook 邮箱');
  check(writes.length === beforeImport + 2 && writes.at(-2).url.endsWith('/mailbox-profiles/import') &&
    writes.at(-2).body.profiles[1].refreshToken === 'token-two' &&
    !JSON.stringify(writes.at(-2)).includes('secret-two'), '导入只提交令牌，不提交密码，不写浏览器存储');
  check(writes.at(-1).body.mode === 'index' && writes.at(-1).body.email === 'batch-one@example.test',
    '导入后直接使用保存的令牌读取第一个邮箱');
  checkMailboxStatus('🟢 已读取');
  check(el('mailbox-test-fields-refreshToken').value === '' && el('mailbox-test-fields-password').value === '',
    '不回显已保存的令牌或密码');
  check(!localStorage.getItem(listKey), '邮箱令牌不写入浏览器存储');

  selectProfile('batch-two@example.test');
  await tick();
  check(el('mail-current-title').textContent === 'batch-two@example.test' && writes.at(-1).body.email === 'batch-two@example.test',
    '选择邮箱后直接刷新，无需授权登录');

  el('mailbox-test-button').click();
  check(el('mail-index').hidden && !el('mailbox-test-form').hidden && !el('mailbox-mode-label').hidden,
    '接码测试切换视图');
  check(el('mailbox-test-email').value === 'batch-two@example.test', '接码测试保留选中邮箱');
  check(el('mailbox-test-fields-provider').value === 'outlook', '接码测试预填邮箱类型');
  check(el('mailbox-test-fields-auth').value === 'oauth2', '接码测试预填认证方式');
  check(el('mailbox-test-fields-clientId').value === mockClient, '接码测试预填 Client ID');
  const beforeTest = writes.length;
  el('mailbox-test-fields-refreshToken').value = 'manual-token';
  el('mailbox-test-submit').click();
  await tick();
  check(writes.length === beforeTest + 1 && writes.at(-1).body.mode === 'connect' &&
    writes.at(-1).body.email === 'batch-two@example.test' && writes.at(-1).body.mailbox.refreshToken === 'manual-token',
    '手动接码测试只用于当前请求');
  check(el('mailbox-test-status').textContent.includes('测试完成'), '接码测试显示结果');
  el('mail-inbox-button').click();
  check(!el('mail-index').hidden && el('mailbox-test-form').hidden && !el('mailbox-test-fields-refreshToken').value,
    '返回收件箱清空测试表单');

  await openImport(`sample@outlook.com - outlook - ${mockClient}`);
  check(el('mail-current-title').textContent === 'sample@outlook.com' &&
    mailboxList.textContent.includes('未保存令牌') && el('mail-index-refresh').hidden, '无令牌邮箱不发起授权登录');
  el('mail-remove').click();
  await tick();

  const longText = 'example@example.test\n'.repeat(2500);
  el('mail-import-open').click();
  addresses.value = longText;
  el('mail-import-list').click();
  await tick();
  check(addresses.maxLength === -1 && addresses.value === longText && el('mail-import-error').textContent.includes('分批'),
    '过长内容在导入时提示，不截断文本');
  addresses.value = 'batch-one@example.test----discard----12345678-abcd-1234-abcd-123456789012----new-token\nBATCH-ONE@example.test\ninvalid';
  const beforeDedupe = writes.length;
  el('mail-import-list').click();
  await tick();
  check(writes.length === beforeDedupe + 2 && writes.at(-2).url.endsWith('/mailbox-profiles/import') &&
    el('mail-import-result').textContent === '新增邮箱 0 · 更新令牌 1 · 重复 1 · 无效 1', '四列去重、校验并更新令牌');

  for (const address of ['batch-one@example.test', 'batch-two@example.test']) {
    selectProfile(address);
    el('mail-remove').click();
    await tick();
  }
  check(!mailboxList.textContent.includes('batch-one@example.test') && !mailboxList.textContent.includes('batch-two@example.test'),
    '移出邮箱只删除保存的记录');

  tab('registration');
  const source = el('browser-account-source');
  check(source.getClientRects().length && !el('browser-account').querySelector('summary'), '准备账号卡片始终展开且没有折叠入口');
  check(source instanceof HTMLSelectElement && !source.multiple && !source.value, '测试邮箱必须从下拉列表单选，不默认选中');
  const option = address => Array.from(source.options).find(item => item.value === address);
  check(option('auto@example.test') && option('auto@example.test').dataset.reason === '', '已保存令牌的邮箱可直接用于注册测试');
  check(option('manual@example.test') && option('manual@example.test').dataset.reason === '未保存 Outlook 令牌',
    '没有令牌的邮箱不能用于注册测试');
  source.value = 'auto@example.test';
  source.dispatchEvent(new Event('change'));
  check(!el('browser-account-add').disabled && !el('browser-account-error').textContent, '选择可用邮箱后可确认测试账号');
  el('browser-account-add').click();
  const password = el('browser-account-password');
  check(source.value === 'auto@example.test' && source.disabled && password.readOnly && password.value.length === 16 &&
    password.type === 'password' && !el('browser-account-ready').hidden, '独立生成密码，默认隐藏');
  el('browser-account-show').click();
  check(password.type === 'text', '支持手动查看密码');
  el('browser-account-clear').click();
  check(!source.value && !password.value && password.type === 'password' && !source.disabled, '清空账号恢复初始状态');
  source.value = 'auto@example.test';
  password.value = '  dummy password  ';
  el('browser-account-add').click();
  el('browser-mode-window').click();
  el('browser-signup-submit').click();
  await tick();
  await tick();
  const signup = writes.findLast(item => item.url.endsWith('/browser-test')).body;
  check(signup.target === 'signup' && signup.mode === 'window' && signup.email === 'auto@example.test' &&
    signup.signupPassword === '  dummy password  ' && Object.keys(signup).length === 4 && !('inboxId' in signup),
    '只发送邮箱和独立注册密码，不发送授权 ID 或凭据');
  check(!source.value && !password.value && el('browser-signup-submit').disabled, '启动后清空账号并防止重复提交');
  check(writes.at(-1).url.endsWith('/browser-test') && !el('browser-code-form').hidden && !el('browser-code').value &&
    el('browser-test-log').textContent.includes('已识别最新六位验证码：987654，已自动填入'), '自动取码日志显示在任务日志中');
  el('browser-code').value = '012345';
  el('browser-code-send').click();
  await tick();
  check(writes.at(-1).url.endsWith('/jobs/test-signup/code') && writes.at(-1).body.code === '012345', '只向当前任务回复验证码');
  check(el('browser-code-form').hidden && !el('browser-code').value, '回复后清空输入');
  tab('mail-index');
  el('mail-inbox-button').click();
  check(el('mail-index').hidden === false, '返回邮箱管理默认收件箱');
}
