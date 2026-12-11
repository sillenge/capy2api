export const report = window.fetch.bind(window);
export const writes = [];
export const mailboxReplies = [];
export const restoredInboxes = [];
export const inboxListReplies = [];
const saved = new Map();
const grantedHosts = new Map();
let browserJob;
let windowPreviews = 0;
let settings = { heartbeatIntervalSeconds: 60, developerMode: false };
window.fetch = async (url, { body, signal } = {}) => {
  if (url.startsWith('blob:')) return report(url);
  if (body) writes.push({ url, body: JSON.parse(body) });
  if (url.endsWith('/mailbox-profiles')) return { ok: true, json: () => [...saved.values()] };
  if (url.endsWith('/mailbox-profiles/import')) {
    const profiles = [];
    let updated = 0;
    for (const { user, provider, clientId, refreshToken } of JSON.parse(body).profiles) {
      const key = user.toLowerCase();
      if (saved.has(key)) {
        if (!refreshToken) continue;
        updated++;
      }
      const profile = { user, provider, clientId, hasRefreshToken: Boolean(refreshToken) };
      saved.set(key, profile);
      profiles.push(profile);
    }
    return { ok: true, json: () => ({ profiles, updated }) };
  }
  if (url.endsWith('/mailbox-profiles/remove')) {
    for (const user of JSON.parse(body).users) saved.delete(user.toLowerCase());
    return { ok: true, json: () => ({ ok: true }) };
  }
  if (url.endsWith('/inboxes')) {
    const user = 'restored@example.test';
    const result = { ok: true, json: () => [...restoredInboxes, { inboxId: 'grant-' + user, user,
      host: 'imap.example.test', port: 993, provider: 'custom', auth: 'password', folders: ['INBOX'] }] };
    return inboxListReplies.length ? inboxListReplies.shift()(result) : result;
  }
  if (url === '/admin/api/mailbox-test') {
    if (mailboxReplies.length) return mailboxReplies.shift()(signal);
    const { mode, email, mailbox, inboxId, useSavedToken } = JSON.parse(body);
    if (mailbox?.password === 'fixture-failure') return new Response(JSON.stringify({type: 'error', message: '模拟失败'}) + '\n');
    const user = mailbox?.user || email || inboxId?.slice(6);
    const host = (useSavedToken ? 'outlook.office365.com' : grantedHosts.get(inboxId)) || 'imap.example.test';
    if (mode === 'index') grantedHosts.set('grant-' + user, host);
    const message = { uid: '32', folder: 'INBOX', validity: '5', subject: '会议通知', from: 'sender@example.test', size: 128, received: Date.now() };
    const result = mode === 'index' ? { inboxId: 'grant-' + user, index: { user, host, port: 993, messages: user === 'signup@example.test' ? [] : [message] } }
      : { detail: { subject: message.subject, text: '明天下午见' } };
    return new Response(JSON.stringify({ type: 'complete', ...result }) + '\n');
  }
  if (url.endsWith('/settings')) {
    settings = JSON.parse(body);
    return { ok: true, json: () => settings };
  }
  if (url.endsWith('/browser-test')) {
    const { target, mode } = JSON.parse(body);
    const preview = target === 'preview';
    const id = preview && mode === 'window' ? 'window-' + ++windowPreviews : preview ? mode : target;
    browserJob = {
      id: 'test-' + id, method: 'browser-test', browserSignup: target === 'signup', preview,
      name: preview ? '本地分步演示' : '官网注册测试', mode, state: 'working', message: '正在准备任务',
    };
    return { ok: true, json: () => browserJob };
  }
  if (url.includes('/jobs/test-')) {
    if (url.endsWith('/cancel')) browserJob = { ...browserJob, state: 'cancelled', message: '已取消' };
    if (browserJob.browserSignup) {
      if (url.endsWith('/mail-code')) return { ok: true, json: () => ({ code: '987654' }) };
      const pending = !url.endsWith('/code');
      browserJob = { ...browserJob, state: pending ? 'code' : 'complete', browserMailReady: pending,
        browserLog: ['9/12 · 等待主进程回复六位测试码', '邮箱取码 · 邮箱登录成功', '邮箱取码 · 已只读打开收信文件夹', '邮箱取码 · 已读取新邮件正文', '邮箱取码 · 已识别最新六位验证码'] };
      return { ok: true, json: () => browserJob };
    }
    if (browserJob.id === 'test-window-2') {
      browserJob = { ...browserJob, state: 'complete', message: '已填入，未提交' };
      return { ok: true, json: () => ({ ...browserJob, browserLog: ['POST /fixture  200 · filled'] }) };
    }
    if (browserJob.id === 'test-window-1') browserJob = { ...browserJob, state: 'failed', message: '未收到步骤确认：4/15 · 等待浏览器就绪' };
    return { ok: true, json: () => ({ ...browserJob, browserLog: ['GET /fixture  200'] }) };
  }
  if (url.endsWith('/account-login')) {
    const { email } = JSON.parse(body);
    if (email === 'json@example.test') return { ok: false, json: () => ({ error: '模拟提交错误' }) };
    const job = { id: 'test', accountId: 'test-account', email, name: email, signup: true, method: 'email', state: 'complete' };
    if (email === 'b@example.test') Object.assign(job, { state: 'code', prompt: { strategy: 'email_code' } });
    return { ok: true, json: () => job };
  }
  const data = (url.endsWith('/session') || url.endsWith('/login')) ? { authenticated: true, csrf: 'test' }
    : url.endsWith('/overview') ? { browserTest: true, browserWindow: true, jobs: browserJob ? [browserJob] : [], accounts: [{ id: 'existing', email: 'existing@example.test' }], keys: [], settings }
    : { id: 'test', signup: true, state: 'complete' };
  return { ok: true, json: () => data };
};
