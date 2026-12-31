import { el, check, tick } from './helpers.js';

export async function testPreview(writes) {
  const change = (id, value) => {
    el(id).value = value;
    el(id).dispatchEvent(new Event('change'));
  };
  const closed = id => new Promise(resolve => el(id).addEventListener('close', resolve, { once: true }));
  const close = async id => {
    const done = closed(id);
    el(id).close();
    await done;
  };
  const submit = () => el('import-submit').click();
  const download = el('import-passwords-download');
  const popup = el('import-passwords-dialog');
  const output = el('import-passwords-text');
  let downloads = 0;
  download.addEventListener('click', event => {
    event.preventDefault(); // Inspect the Blob without saving plaintext to disk.
    downloads++;
  });
  const settings = el('mailbox-fields').querySelector('[data-imap-settings]');
  el('managed-add').click();
  check(!el('account-demo') && !el('account-fields').hidden && !el('account-intent').matches(':disabled'), '添加账号直接显示可用表单');
  check(el('account-fields').lastElementChild === el('account-name-label') && !el('account-name').required, '账号备注位于表单末尾且可选');
  check(settings.hidden && !el('mailbox-fields').hidden, '注册时默认隐藏 IMAP 设置');
  change('mailbox-fields-provider', 'custom');
  check(!settings.hidden, '自定义 IMAP 时可配置服务器');
  el('mailbox-fields-port').value = '0';
  change('mailbox-fields-provider', 'auto');
  check(settings.hidden && !el('mailbox-fields-port').willValidate, '隐藏的配置不参与校验');
  el('test-account-mailbox').click();
  check(!el('mailbox-test-fields').querySelector('[data-imap-settings]').hidden && el('mailbox-test-fields-port').value === '993', '收信测试展示设置并使用默认端口');
  await close('mailbox-test-dialog');
  change('account-intent', 'signin');
  check(el('login-method-label').hidden && el('mailbox-fields').hidden && el('account-directory-label').hidden &&
    !el('login-password-label').hidden && el('login-password').required && el('signup-password-label').hidden,
    '登录已有账号改用 Capy 账号密码，隐藏邮箱验证方式');
  change('account-email', 'local@example.test');
  el('login-password').value = 'account-password';
  el('login-show').click();
  check(el('login-password').type === 'text' && !el('login-password-hint').hidden, '账号密码可按需显示且不会保存');
  el('login-show').click();
  check(el('login-password').type === 'password', '账号密码默认隐藏');
  await close('account-dialog');
  el('import-button').click();
  check(!el('import-demo') && !el('import-fields').hidden && !el('import-mode').matches(':disabled'), '批量导入直接显示可用表单');
  check(el('import-mode').value === 'signin', '默认登录');
  change('import-mode', 'signup');
  check(!el('import-register-mode-options').hidden && el('import-register-mode').value === 'cli' &&
    !el('import-register-window').disabled && el('import-register-mode-hint').textContent.includes('命令行模式'),
    '注册模式默认命令行并允许切换到可视化窗口');
  check(el('import-password-mode').value === 'email' && el('import-custom-password').hidden &&
    el('import-password-hint').textContent.includes('邮箱密码'),
    '注册密码默认使用邮箱密码，不显示自定义输入框');
  change('import-password-mode', 'random');
  check(el('import-custom-password').hidden && el('import-password-hint').textContent.includes('随机'),
    '随机密码模式隐藏自定义输入框');
  change('import-password-mode', 'custom');
  check(!el('import-custom-password').hidden && el('import-password-hint').textContent.includes('覆盖'),
    '自己设置模式显示自定义输入框');
  el('import-password-mode').value = 'email';
  el('import-password-mode').dispatchEvent(new Event('change'));
  change('import-register-mode', 'window');
  const prefer = el('import-default');
  prefer.click();
  check(localStorage.getItem('capy-admin-import-mode') === 'signup', '保存本浏览器的默认导入模式');
  const source = el('import-source');
  source.value = '["first@example.test"]';
  change('import-directory', 'local@example.test');
  change('import-directory', 'local@example.test');
  check(source.value === '["first@example.test","local@example.test"]', '从邮箱管理追加地址时保留 JSON 名单并去重');
  source.value = '';
  const signupClipboard = new DataTransfer();
  signupClipboard.setData('text/plain', 'demo@example.test----placeholder\nnext@example.test');
  check(source.dispatchEvent(new ClipboardEvent('paste', { clipboardData: signupClipboard, cancelable: true, bubbles: true })) &&
    !source.value && !source.disabled, '注册名单使用原生粘贴，不拦截或改写剪贴板内容');
  source.value = 'invalid----private';
  submit();
  check(el('import-error').textContent.includes('第 1 项') && !el('import-error').textContent.includes('private'), '无效邮箱不回显凭据');
  source.value = 'a@example.test\n'.repeat(101);
  submit();
  check(el('import-error').textContent.includes('100'), '限制导入数量');
  source.value = 'a@outlook.com--------client----token\nD*continued\nA@outlook.com\nb@example.test\nexisting@example.test';
  submit();
  const list = el('import-emails');
  check(!source.value && list.length === 2 && list.value === 'a@outlook.com', '解析后清除原文、合并续行、去重并跳过已有账号');
  check(popup.open && downloads === 1 && !writes.length, '整批只弹窗和下载一次，不提交注册');
  const file = await (await fetch(download.href)).text();
  check(download.download.endsWith('.txt') && output.value === file, '弹窗与 TXT 文件一致');
  const [a, b] = file.split('\n').map(row => row.split('\t')[1]);
  check(file === `a@outlook.com\t${a}\nb@example.test\t${b}` && a !== b && a.length === 16 && b.length === 16, '只导出待注册邮箱和独立密码');
  await close(popup.id);
  check(!output.value && !download.hasAttribute('href'), '关闭时清理明文和下载链接');
  check(el('import-mode-options').hidden && el('import-mode').matches(':disabled'), '第二步隐藏模式选择');
  check(el('import-cancel').hidden && !el('import-back').hidden && el('import-submit').textContent === '开始注册并登录', '第二步操作按钮');
  el('import-back').click();
  check(source.value === 'a@outlook.com\nb@example.test' && !writes.length, '返回只保留邮箱，不提交注册');
  check(!el('import-mode-options').hidden && prefer.checked && !el('import-cancel').hidden && el('import-back').hidden, '返回恢复第一步');
  submit();
  check(popup.open && output.value === file && downloads === 2, '重新预览保留同一邮箱已导出的密码');
  await close(popup.id);
  check(/[A-Z]/.test(a) && /[a-z]/.test(a) && /\d/.test(a) && /\W/.test(a), '生成符合要求的强密码');
  list.selectedIndex = 1;
  submit();
  submit();
  await tick();
  check(writes.length === 1 && writes[0].url === '/admin/api/account-import-signup', '批量提交全部待注册账号，重复点击不会重复提交');
  const body = writes[0].body;
  check(body.mode === 'window' && body.accounts.length === 2 &&
    body.accounts[0].email === 'a@outlook.com' && body.accounts[0].signupPassword === a &&
    body.accounts[1].email === 'b@example.test' && body.accounts[1].signupPassword === b &&
    !('mailbox' in body) && !('name' in body), '整批账号和各自密码进入注册队列，不携带邮箱密码');
  check(!el('import-dialog').open, '加入注册队列后关闭批量导入窗口');
  el('import-button').click();
  check(el('import-back').hidden && !el('import-cancel').hidden, '重新打开后恢复第一步按钮');
  check(el('import-mode').value === 'signup' && prefer.checked && !el('import-mode-options').hidden, '下次打开时使用已保存的注册模式');
  check(el('import-register-mode').value === 'cli', '重新打开后注册方式恢复默认命令行');
  source.value = JSON.stringify([{ email: 'json@example.test', mailbox: { password: 'private' } }]);
  change('import-password-mode', 'custom');
  el('import-password').value = '  example only  ';
  el('import-password').dispatchEvent(new Event('input'));
  submit();
  check(list.value === 'json@example.test' && !source.value, 'JSON 只提取邮箱');
  check(!popup.open && downloads === 2 && el('import-passwords-view').hidden, '自定义密码不明文导出');
  submit();
  await tick();
  check(writes.length === 2 && writes[1].url === '/admin/api/account-import-signup' &&
    writes[1].body.mode === 'cli' && writes[1].body.accounts.length === 1 &&
    writes[1].body.accounts[0].email === 'json@example.test' &&
    writes[1].body.accounts[0].signupPassword === '  example only  ', '保留自定义密码首尾空格并提交默认注册模式');
  check(list.length === 1 && !el('import-back').disabled && el('import-error').textContent === '模拟提交错误', '提交失败保留名单并允许返回');
  el('import-back').click();
  change('import-mode', 'signin');
  check(!prefer.checked && localStorage.getItem('capy-admin-import-mode') === 'signup', '临时切换不改变默认模式');
  check(!list.length && !source.disabled && !el('import-password').value && el('import-signup').disabled, '切换登录清除注册信息');
  prefer.click();
  check(localStorage.getItem('capy-admin-import-mode') === 'signin', '可将默认模式切回登录');
  prefer.click();
  check(localStorage.getItem('capy-admin-import-mode') === null, '取消勾选清除偏好');
  source.value = 'login@example.test----fixture';
  el('import-concurrency').value = '2';
  const imported = closed('import-dialog');
  submit();
  await imported;
  check(writes.length === 3 && writes[2].url === '/admin/api/account-import' && writes[2].body.source === 'login@example.test----fixture' && !writes[2].body.signupPassword && writes[2].body.concurrency === 2 && writes[2].body.group === 'default', '原批量登录保持独立且携带并发线程数与分组');
  const relogin = [...el('accounts-body').querySelectorAll('button')].find(button => button.textContent === '重新登录');
  relogin.click();
  await tick();
  check(el('account-dialog').open && el('account-intent').value === 'signin' &&
    !el('login-password').required && el('login-password').placeholder.includes('默认密码') &&
    el('login-password-hint').textContent.includes('注册并登录的账号使用注册时的密码') &&
    el('login-password-hint').textContent.includes('默认是邮箱密码'),
    '重新登录留空即复用默认密码');
  el('account-submit').click();
  await tick();
  await tick();
  const reloginBody = writes.at(-1).body;
  check(writes.at(-1).url === '/admin/api/account-login' && reloginBody.accountId === 'existing' &&
    reloginBody.useSavedPassword === true && !('password' in reloginBody),
    '重新登录只提交使用旧密码标记，不回传密码');
  check(!el('account-dialog').open, '旧密码登录完成后关闭窗口');
  el('import-button').click();
  check(el('import-mode').value === 'signin', '重新打开默认登录模式');
  change('import-mode', 'signup');
  const client = '00000000-abcd-0000-abcd-111111111111';
  source.value = `reuse@outlook.com--------${client}----token-value`;
  submit();
  await close(popup.id);
  const beforeReuse = writes.length;
  submit();
  await tick();
  const reuse = writes[beforeReuse].body;
  check(writes[beforeReuse].url === '/admin/api/account-import-signup' && reuse.accounts.length === 1 &&
    reuse.accounts[0].email === 'reuse@outlook.com' &&
    reuse.accounts[0].mailbox.provider === 'outlook' &&
    reuse.accounts[0].mailbox.clientId === client &&
    reuse.accounts[0].mailbox.refreshToken === 'token-value',
    '批量注册把 Outlook 四列邮箱信息一并提交，供邮箱管理复用');
  el('import-button').click();
  change('import-mode', 'signup');
  const beforeMailboxPassword = writes.length;
  const beforeDownloads = downloads;
  el('import-concurrency').value = '4';
  source.value = 'mailpw@example.test----mailbox-pass\noutlook-pw@outlook.com----outlook-mailbox-pass----' +
    '00000000-abcd-0000-abcd-111111111111----token-x';
  submit();
  check(!popup.open && downloads === beforeDownloads, '使用邮箱密码时不再生成或导出随机密码');
  check(el('import-summary').textContent.includes('2 个使用邮箱密码'), '预览显示邮箱密码数量');
  submit();
  await tick();
  const pwBody = writes[beforeMailboxPassword].body;
  check(writes[beforeMailboxPassword].url === '/admin/api/account-import-signup' &&
    pwBody.accounts.find(item => item.email === 'mailpw@example.test').signupPassword === 'mailbox-pass' &&
    pwBody.accounts.find(item => item.email === 'outlook-pw@outlook.com').signupPassword === 'outlook-mailbox-pass',
    '默认注册密码取每行邮箱密码');
  check(writes[beforeMailboxPassword].body.concurrency === 4, '批量注册携带并发线程数');
  el('import-button').click();
  change('import-mode', 'signup');
  change('import-password-mode', 'custom');
  el('import-password').value = 'explicit-default';
  source.value = 'override@example.test----mailbox-pass';
  submit();
  submit();
  await tick();
  check(writes.at(-1).body.accounts[0].signupPassword === 'explicit-default', '显式填写的默认密码优先于邮箱密码');
  el('import-button').click();
  change('import-mode', 'signup');
  change('import-password-mode', 'random');
  const beforeRandom = writes.length;
  const beforeRandomDownloads = downloads;
  source.value = 'rand-one@example.test----mailbox-pass\nrand-two@example.test';
  submit();
  const randomFile = await (await fetch(download.href)).text();
  const randomRows = randomFile.split('\n').map(row => row.split('\t'));
  check(popup.open && downloads === beforeRandomDownloads + 1 && randomRows.length === 2 &&
    randomRows.every(([email, password]) => /^[^@]+@example\.test$/.test(email) && password.length === 16) &&
    !randomRows.some(([, password]) => password === 'mailbox-pass'),
    '随机密码模式为全部邮箱生成独立密码并导出');
  await close(popup.id);
  submit();
  await tick();
  check(writes.length === beforeRandom + 1 && writes.at(-1).url === '/admin/api/account-import-signup' &&
    writes.at(-1).body.accounts.length === 2 &&
    writes.at(-1).body.accounts.every(item => randomRows.some(([email, password]) =>
      email === item.email && password === item.signupPassword)),
    '随机密码模式不采用邮箱密码');
  document.querySelector('[data-tab="accounts"]').click();
  await tick();
  check([...el('account-group-filter').options].some(option => option.value === 'vip'), '账号分组筛选包含已配置分组');
  el('accounts-select-group').click();
  el('accounts-move-group').value = 'vip';
  el('accounts-move').click();
  await tick();
  await tick();
  check(writes.at(-1).url === '/admin/api/accounts/move' && writes.at(-1).body.group === 'vip' &&
    writes.at(-1).body.ids.length === 1, '分组内账号可一键全选并批量移动');
}
