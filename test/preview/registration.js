import { el, check, tick, checkMailboxStatus } from './helpers.js';

export async function testRegistration(writes) {
  const tab = name => document.querySelector(`[data-tab="${name}"]`).click();
  tab('mail-index');
  check(el('mail-account-list').childElementCount === 2 && el('mail-account-list').textContent.includes('local@example.test'), '本机列表与已登录邮箱合并去重');
  const checkbox = el('mail-all').getBoundingClientRect();
  const counter = el('mail-checked-count').getBoundingClientRect();
  check(el('mail-checked-count').textContent === '0/2' && checkbox.right < counter.left &&
    Math.abs(checkbox.y + checkbox.height / 2 - counter.y - counter.height / 2) < 1, '全选复选框、文字与计数在同一行居中对齐');
  el('mail-account-list').querySelector('button').click();
  check(el('mail-current-title').textContent === 'local@example.test' && el('mail-index-refresh').hidden, '恢复的本地地址不视为已授权');
  checkMailboxStatus('⚪ 未连接');
  el('mail-remove').click();
  await tick();
  check(el('mail-index-button').matches('.sidebar .active') && el('mailbox-test-button').closest('#mail-workspace') && !el('mail-index').hidden, '接码测试合并到邮箱管理，默认收件箱');
  check(el('mail-current-title').textContent === 'restored@example.test' && !el('mail-index-refresh').hidden &&
    el('mailbox-test-form').hidden && !el('mailbox-test-fields-password').value, '刷新管理页后恢复已登录邮箱，无需重新输入密码');
  checkMailboxStatus('🟢 已连接');
  el('mail-index-refresh').click();
  checkMailboxStatus('🔵 连接中');
  await tick();
  checkMailboxStatus('🟢 已连接');
  check(writes.at(-1).body.inboxId === 'grant-restored@example.test' && el('mail-index-rows').textContent.includes('会议通知'), '恢复后使用会话授权读取收件箱');
  el('mail-remove').click();
  await tick();
  check(writes.at(-1).url.endsWith('/mailbox-profiles/remove') && writes.at(-1).body.inboxIds[0] === 'grant-restored@example.test', '移出时同步撤销服务端授权');
  check(!el('mail-import-accounts') && el('mail-import-open') instanceof HTMLButtonElement, '只保留批量导入邮箱按钮');
  check([...el('mail-views').children].map(node => node.textContent).join(',') === '收件箱,邮箱信息,接码测试', '邮箱功能选项卡顺序');
  el('mail-import-open').click();
  check(el('mail-import-dialog').open, '批量导入弹窗');
  const addresses = el('mail-addresses');
  const mockClient = '9e5f94bc-e8a4-4e73-b8be-63364c29d753';
  const listKey = 'capy-admin-mailbox-profiles';
  const dialog = el('mail-import-dialog');
  const infoEmail = el('mailbox-test-email');
  const infoClient = el('mailbox-test-fields-clientId');
  const infoToken = el('mailbox-test-fields-refreshToken');
  const connect = el('mailbox-test-submit');
  const mailboxList = el('mail-account-list');
  const beforeMailboxImport = writes.length;
  check([...dialog.querySelectorAll('.dialog-footer button')].map(button => button.textContent).join(',') === '取消,导入邮箱' &&
    !el('mail-preview'), '导入弹窗仅保留普通导入，移除模拟填写界面');
  addresses.value = `batch-one@example.test----secret-one----${mockClient}----token-one\nbatch-two@example.test----secret-two----${mockClient}----token-two`;
  const importClosed = new Promise(resolve => dialog.addEventListener('close', resolve, { once: true }));
  el('mail-import-list').click();
  await importClosed;
  check(!dialog.open && !addresses.value && mailboxList.children.length === 2 &&
    el('mail-info-button').classList.contains('active') && !el('mailbox-test-form').hidden && !connect.hidden && !connect.disabled,
    '导入后打开正常的邮箱信息表单');
  check(infoEmail.value === 'batch-one@example.test' && infoClient.value === mockClient && !infoToken.value && !el('mail-connect-saved').hidden &&
    el('mailbox-test-fields-provider').value === 'outlook' && el('mailbox-test-fields-auth').value === 'oauth2' &&
    !infoToken.matches(':disabled') && !infoToken.readOnly && !el('mailbox-test-fields-password').value,
    '导入后提供已保存的令牌入口，不回显令牌和密码');
  mailboxList.querySelectorAll('.nav-item')[1].click();
  check(infoEmail.value === 'batch-two@example.test' && !infoToken.value && !el('mail-connect-saved').hidden, '通过普通邮箱列表切换导入记录');
  check(!localStorage.getItem(listKey) && writes.length === beforeMailboxImport + 1 &&
    writes.at(-1).url.endsWith('/mailbox-profiles/import') && writes.at(-1).body.profiles[1].refreshToken === 'token-two' &&
    !JSON.stringify(writes.at(-1)).includes('secret-two'), '导入将令牌提交服务端，不提交密码，不写浏览器存储');
  tab('accounts');
  tab('mail-index');
  el('mail-info-button').click();
  check(infoEmail.value === 'batch-two@example.test' && !infoToken.value, '离开邮箱管理后清除暂存的 Refresh Token');
  el('mail-remove').click();
  await tick();
  el('mail-remove').click();
  await tick();
  el('mail-import-open').click();
  addresses.value = `sample@outlook.com - outlook - ${mockClient}`;
  el('mail-import-list').click();
  await tick();
  check(el('mailbox-test-fields-auth').value === 'oauth2' && infoClient.value === mockClient &&
    !infoToken.value, '不含令牌时仅预填公开应用 ID');
  el('mail-remove').click();
  await tick();
  el('mail-import-open').click();
  const clipboardData = new DataTransfer();
  clipboardData.setData('text/plain', [
    'demo@hotmail.com----discard-a----12345678-abcd-1234-abcd-123456789012----discard-b',
    'DEMO@hotmail.com----ignored----12345678-abcd-1234-abcd-123456789012----ignored',
    'invalid@outlook.com----discard-a----invalid----discard-b',
  ].join('\r\n'));
  const beforePaste = writes.length;
  const longText = 'example@example.test\n'.repeat(2500);
  addresses.value = longText;
  el('mail-import-list').click();
  await tick();
  check(addresses.maxLength === -1 && addresses.value === longText && el('mail-import-error').textContent.includes('分批'), '过长内容在导入时提示，不截断文本');
  addresses.value = '';
  // Synthetic paste events do not perform the native insertion.
  check(addresses.dispatchEvent(new ClipboardEvent('paste', { clipboardData, cancelable: true, bubbles: true })) &&
    !addresses.value, '邮箱框不拦截粘贴、不自动替换原文');
  const original = clipboardData.getData('text/plain').replace(/\r\n/g, '\n');
  addresses.value = original;
  addresses.dispatchEvent(new InputEvent('input', { inputType: 'insertFromPaste', bubbles: true }));
  check(addresses.value === original, '含四列及无效行的多行输入在导入前不变');
  el('mail-import-list').click();
  await tick();
  check(el('mail-import-result').textContent === '新增未连接邮箱 1 · 重复 1 · 无效 1' && writes.length === beforePaste + 1, '四列去重、校验并保存');
  check(el('mailbox-test-email').value === 'demo@hotmail.com' && el('mailbox-test-fields-auth').value === 'oauth2' &&
    el('mailbox-test-fields-clientId').value === '12345678-abcd-1234-abcd-123456789012' &&
    !el('mailbox-test-fields-password').value && !infoToken.value && !el('mail-connect-saved').hidden, 'Hotmail 四列预填邮箱、应用 ID 并提供授权入口');
  check(!el('mail-import-dialog').open && !addresses.value && el('mail-info-button').classList.contains('active') &&
    !el('mailbox-test-form').hidden && el('mail-index').hidden && el('mailbox-mode-label').hidden, '导入后只显示邮箱信息表单');
  check(!localStorage.getItem(listKey) && writes.at(-1).body.profiles[0].refreshToken === 'discard-b', '令牌只随导入提交一次');
  el('mail-connect-saved').click();
  await tick();
  check(writes.at(-1).body.useSavedToken && !writes.at(-1).body.mailbox && !writes.at(-1).body.inboxId,
    '点击使用已保存令牌时不发送表单和凭据');
  el('mail-remove').click();
  await tick();
  check(!localStorage.getItem(listKey), '移出最后一个邮箱清空本地列表');
  const beforeImport = writes.length;
  const boxes = el('mail-account-list');
  el('mail-import-open').click();
  el('mail-addresses').value = 'Existing@example.test\nnew@example.test - gmail\ninvalid\ninvalid@example.test - pass - id - token';
  el('mail-import-list').click();
  await tick();
  check(boxes.children.length === 2 && writes.length === beforeImport + 1 && writes.at(-1).url.endsWith('/mailbox-profiles/import'), '只导入地址并去重，不自动连接');
  boxes.lastElementChild.querySelector('button').click();
  check(el('mailbox-test-fields-provider').value === 'gmail', '批量预填邮箱服务商');
  check(el('mailbox-test-email').value === 'new@example.test', '切换邮箱并带入地址');
  el('mailbox-test-button').click();
  check(el('mail-index').hidden && !el('mailbox-mode-label').hidden && el('mailbox-test-email').value === 'new@example.test', '切换到接码测试时保留当前邮箱');
  check(el('mailbox-test-form').getClientRects().length && !el('mailbox-test-dialog').open && boxes.getClientRects().length, '测试表单和邮箱列表同时可见');
  boxes.firstElementChild.querySelector('button').click();
  check(el('mail-index').hidden && el('mailbox-test-email').value === 'Existing@example.test', '测试页切换邮箱不退出测试视图');
  boxes.lastElementChild.querySelector('button').click();
  el('mailbox-test-fields-password').value = 'temporary';
  el('mail-inbox-button').click();
  check(!el('mail-index').hidden && !el('mailbox-test-fields-password').value && el('mailbox-test-email').value === 'new@example.test', '返回收件箱清空授权并保留邮箱');
  el('mail-info-button').click();
  el('mailbox-test-fields-password').value = 'fixture-failure';
  el('mailbox-test-submit').click();
  await tick();
  checkMailboxStatus('🔴 连接失败');
  check(el('mail-info-button').classList.contains('active') && el('mailbox-test-error').textContent.includes('模拟失败') &&
    !localStorage.getItem(listKey), '连接出错时停留在邮箱信息，不保存密码');
  el('mailbox-test-fields-password').value = 'fixture';
  el('mailbox-test-submit').click();
  checkMailboxStatus('🔵 连接中');
  el('mailbox-test-stop').click();
  await tick();
  checkMailboxStatus('🔴 连接失败');
  el('mailbox-test-submit').click();
  await tick();
  checkMailboxStatus('🟢 已连接');
  const source = el('browser-account-source');
  check(!source.disabled && source.options[1]?.value === 'new@example.test', '手动连接成功后立即同步注册测试邮箱，无需切换页面或刷新');
  check(!el('mail-index').hidden && el('mailbox-test-form').hidden && el('mail-index-rows').textContent.includes('会议通知'), '连接成功后切回收件箱显示主题');
  el('mail-index-rows').querySelector('.mail-subject').click();
  await tick();
  check(writes.at(-1).body.ref.uid === 32 && el('mail-body').textContent === '明天下午见' && !el('mail-detail').hidden, '按 UID 打开单封邮件');
  boxes.firstElementChild.querySelector('button').click();
  check(!el('mail-body').textContent && !el('mailbox-test-fields-password').value && !el('mail-index-rows').children.length, '切换邮箱时清理授权和正文');
  boxes.lastElementChild.querySelector('button').click();
  check(el('mail-index-rows').textContent.includes('会议通知'), '再次选择邮箱显示该邮箱快照');
  el('mail-index-refresh').click();
  await tick();
  check(writes.at(-1).url === '/admin/api/mailbox-test', '邮箱刷新使用管理 API 地址');
  check(writes.at(-1).body.inboxId && !writes.at(-1).body.mailbox && !el('mailbox-test-fields-password').value, '刷新只使用授权标识，不重新发送密码');
  tab('registration');
  el('browser-account').open = true;
  check(source instanceof HTMLSelectElement && !source.multiple && !source.value, '测试邮箱必须从下拉列表单选，不默认选中');
  check(source.length === 2 && source.options[1].value === 'new@example.test', '已登录邮箱可选');
  el('browser-account-manage').click();
  check(!el('mailbox-panel').hidden, '可以直接前往邮箱管理');
  el('mail-remove').click();
  await tick();
  check(boxes.children.length === 1, '移出单个邮箱');
  el('mail-info-button').click();
  el('mailbox-test-fields-password').value = 'fixture';
  el('mailbox-test-submit').click();
  await tick();
  el('mail-import-open').click();
  el('mail-addresses').value = 'pending@example.test';
  el('mail-import-list').click();
  await tick();
  tab('registration');
  check(source.length === 2 && !source.disabled, '只显示仍已连接的邮箱');
  source.value = 'Existing@example.test';
  source.dispatchEvent(new Event('change'));
  check(source.value && el('browser-account-error').textContent.includes('已在号池中') &&
    el('browser-account-add').disabled && el('browser-signup-submit').disabled, '已入池邮箱可选择并提示原因，不能重复注册');
  el('browser-account-manage').click();
  for (const address of ['fresh@example.test', 'signup@example.test']) {
    el('mail-new').click();
    el('mailbox-test-email').value = 'alias@example.test';
    el('mailbox-test-fields-user').value = address;
    el('mailbox-test-fields-password').value = 'private-mail-grant';
    el('mailbox-test-submit').click();
    await tick();
  }
  tab('registration');
  check(el('mailbox-panel').hidden, '离开收信页时隐藏表单');
  check(!el('registration-panel').hidden && el('accounts-panel').hidden && el('add-button').hidden, '侧栏切换至独立注册测试页');
  check(el('browser-test-fields').querySelectorAll('button').length === 2, '只保留官网注册和本地演示入口');
  check(el('browser-mode-cli').checked, '默认命令行模式');
  check(el('browser-signup-submit').disabled, '未确认测试账号前不能自动提交官网');
  const password = el('browser-account-password');
  const beforeDraft = writes.length;
  check(Array.from(source.options, option => option.value).join(',') === ',Existing@example.test,fresh@example.test,signup@example.test',
    '按实际登录地址列出邮箱，包括空收件箱，不使用目标别名');
  check(!el('mailbox-test-fields-password').value && !password.value, '离开邮箱管理清除授权，不复用邮箱密码');
  const { state } = await import('/admin/js/state.js');
  const { syncBrowserMailboxes } = await import('/admin/js/registration-account.js');
  const previous = state.accounts;
  state.accounts = [...previous, { email: 'FRESH@example.test', loginStatus: 'failed', signupPlaceholder: true }];
  syncBrowserMailboxes();
  source.value = 'fresh@example.test';
  source.dispatchEvent(new Event('change'));
  check(!el('browser-account-add').disabled && !el('browser-account-error').textContent, '首次登录失败记录不阻止已连接邮箱确认');
  el('browser-account-add').click();
  state.accounts = previous;
  check(source.value === 'fresh@example.test' && source.disabled && password.readOnly, '确认后锁定测试邮箱和密码');
  check(password.value.length === 16 && password.type === 'password' && !el('browser-account-ready').hidden, '独立生成密码，默认隐藏');
  el('browser-account-show').click();
  check(password.type === 'text', '支持手动查看密码');
  el('browser-account-clear').click();
  check(!source.value && !password.value && password.type === 'password' && !source.disabled, '清空账号恢复初始状态');
  source.value = 'signup@example.test';
  password.value = '  test-only  ';
  el('browser-account-add').click();
  check(source.value === 'signup@example.test' && password.value === '  test-only  ' && writes.length === beforeDraft, '只使用手工指定的注册密码，不提交请求');
  el('browser-preview-submit').click();
  await tick();
  check(writes.at(-1).body.mode === 'cli' && writes.at(-1).body.target === 'preview' && !('email' in writes.at(-1).body), '命令行演示不提交邮箱');
  check(el('browser-test-log').textContent.includes('GET /fixture') && el('browser-test-fields').disabled, '运行期间读取访问日志并禁止重复启动');
  check(Object.keys(writes.at(-1).body).length === 2, '本地演示不发送测试账号或密码');
  tab('accounts');
  check(!source.value && !password.value, '切换页面立即清理测试账号');
  tab('registration');
  await tick();
  check(!el('browser-test-stop').hidden, '回到测试页继续查看同一任务');
  el('browser-test-stop').click();
  await new Promise(resolve => setTimeout(resolve, 550));
  check(writes.at(-1).url.endsWith('/jobs/test-cli/cancel') && !el('browser-test-fields').disabled, '取消任务恢复表单');
  el('browser-mode-window').click();
  el('browser-preview-submit').click();
  await tick();
  check(writes.at(-1).body.mode === 'window', '可切换为窗口模式');
  check(el('browser-test-status').textContent.includes('4/15') && el('browser-test-stop').hidden, '失败后显示中断步骤');
  el('browser-preview-submit').click();
  await tick();
  check(writes.at(-1).body.target === 'preview' && writes.at(-1).body.mode === 'window' && !('email' in writes.at(-1).body), '窗口演示不提交邮箱');
  check(el('browser-test-log').textContent.includes('filled') && el('browser-test-status').textContent.includes('未提交'), '分步演示展示停止状态');
  source.value = 'signup@example.test';
  password.value = '  dummy password  ';
  el('browser-account-add').click();
  el('browser-signup-submit').click();
  await tick();
  const signup = writes.findLast(item => item.url.endsWith('/browser-test')).body;
  check(signup.target === 'signup' && signup.mode === 'window' && signup.email === 'signup@example.test' &&
    signup.signupPassword === '  dummy password  ' && signup.inboxId === 'grant-signup@example.test' && Object.keys(signup).length === 5, '只发送选中的邮箱、授权 ID 和独立注册密码，保留首尾空格');
  check(!source.value && !password.value && el('browser-signup-submit').disabled, '启动后清空账号并防止重复提交');
  check(!el('browser-code-form').hidden && el('browser-test-fields').disabled, '主进程请求验证码时显示回复表单');
  check(writes.at(-1).url.endsWith('/browser-test') &&
    !el('browser-mail-notice').hidden && el('browser-mail-notice').textContent.includes('最新验证码：987654') &&
    !el('browser-test-log').textContent.includes('987654') && !el('browser-code').value, '日志区临时显示取码结果，不记录到历史或自动回复');
  check(['邮箱登录成功', '已只读打开收信文件夹', '已读取新邮件正文', '已识别最新六位验证码']
    .every(step => el('browser-test-log').textContent.includes(step)), '邮箱检查里程碑显示在主日志，无需发起邮箱测试');
  el('browser-code').value = '012345';
  el('browser-code-send').click();
  await tick();
  check(writes.at(-1).url.endsWith('/jobs/test-signup/code') && writes.at(-1).body.code === '012345', '只向当前任务回复验证码');
  check(el('browser-code-form').hidden && !el('browser-code').value &&
    el('browser-mail-notice').hidden && !el('browser-mail-notice').textContent, '回复后清空输入与实时验证码');
}
