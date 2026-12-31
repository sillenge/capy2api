export const report = window.fetch.bind(window);
export const writes = [];
export const sharedKeys = [];
export const mailboxReplies = [];
const saved = new Map();
export const native = { accounts: [], keys: [], writable: true, revision: 'fixture' };
function gateway(route, body) {
  const event = { time: new Date(Date.now() - 30000), ok: true, model: 'fixture-model', duration_ms: 84 };
  switch (route) {
    case 'overview': return { pool: { strategy: 'round-robin' }, server: {} };
    case 'request_metrics': return { completed: 4, succeeded: 3, failed: 1, success_rate: 0.75, by_key: { 'fixture-key': { requests: 4, success_rate: 0.75 } }, recent: [event] };
    case 'request_logs': return { enabled: true, entries: [event] };
    case 'logs': return { entries: [{ ts: event.time, ch: 'sys', text: 'fixture-log' }] };
    case 'models': return { free: [{ id: event.model }] };
    case 'config': return { writable: true, models: { ads_only: true } };
    case 'login/start': return { login_id: 'fixture-login' };
    case 'login/verify':
      if (body.login_id !== 'fixture-login') throw new Error('登录流程不匹配');
      native.accounts = [{ uid: 'fixture', email: 'direct@example.test', healthy: true, enabled: true }];
      return { ok: true };
    case 'keys':
      if (body.revision !== native.revision) throw new Error('密钥列表已变化');
      native.keys = body.keys.map(({ key, ...spec }) => ({ ...spec, key_masked: 'sk-c…stub' }));
      native.revision += '1';
      return { ok: true };
    case 'usage': return { accounts: [] };
    default: throw new Error(`未知网关接口 ${route}`);
  }
}
let browserJob;
let windowPreviews = 0;
let settings = { heartbeatIntervalSeconds: 1800, developerMode: false, loginConcurrency: 5, registrationConcurrency: 1 };
let accountGroups = ['default', 'vip'];
let defaultGroup = 'default';
window.fetch = async (url, { body, signal } = {}) => {
  if (url.startsWith('blob:')) return report(url);
  if (body) writes.push({ url, body: JSON.parse(body) });
  if (url.startsWith('/admin/api/gateway/')) return { ok: true, json: () => gateway(url.slice('/admin/api/gateway/'.length).split('?')[0], body && JSON.parse(body)) };
  if (url.endsWith('/accounts/existing/heartbeat')) return { ok: true, json: () => ({ healthy: true, elapsedMs: 42 }) };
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
  if (url.endsWith('/accounts/existing/failures')) return Response.json({ failures: 1, recent: [{ at: '2026-12-21T10:00:00Z', model: 'model-1', status: 429, durationMs: 80, reason: '请求受限' }] });
  if (url.endsWith('/pools')) return { ok: true, json: () => ({}) };
  if (url === '/admin/api/mailbox-test') {
    if (mailboxReplies.length) return mailboxReplies.shift()(signal);
    const { mode, email, mailbox } = JSON.parse(body);
    if (mailbox?.password === 'fixture-failure') return new Response(JSON.stringify({type: 'error', message: '模拟失败'}) + '\n');
    const user = mailbox?.user || email;
    const host = 'outlook.office365.com';
    const message = { uid: '32', folder: 'INBOX', validity: '5', subject: '会议通知', from: 'sender@example.test', size: 128, received: Date.now() };
    const messages = user === 'signup@example.test' ? [] : [message];
    const result = mode === 'index' ? { index: { user, host, port: 993, messages } }
      : mode === 'message' ? { detail: { subject: message.subject, text: '明天下午见' } }
      : { message: '测试完成', code: '123456' };
    return new Response(JSON.stringify({ type: 'complete', ...result }) + '\n');
  }
  if (url.endsWith('/account-groups')) {
    const input = JSON.parse(body);
    accountGroups = input.groups;
    defaultGroup = input.defaultGroup || input.groups[0];
    return { ok: true, json: () => ({ groups: accountGroups, defaultGroup }) };
  }
  if (url.endsWith('/account-groups/delete')) {
    const { group, mode } = JSON.parse(body);
    accountGroups = accountGroups.filter(name => name !== group);
    return { ok: true, json: () => ({ groups: accountGroups, defaultGroup, moved: mode === 'move' ? 1 : 0, deleted: mode === 'delete' ? 1 : 0, revokedKeys: 0 }) };
  }
  if (url.endsWith('/keys/shared/group')) {
    const { from, group } = JSON.parse(body);
    if (sharedKeys[0].group !== from) throw new Error('未校验原分组');
    sharedKeys[0].group = group;
    return { ok: true, json: () => ({ ok: true }) };
  }
  if (url.endsWith('/accounts/move')) {
    const { ids } = JSON.parse(body);
    return { ok: true, json: () => ({ moved: ids.length }) };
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
      const pending = !url.endsWith('/code');
      browserJob = { ...browserJob, state: pending ? 'code' : 'complete',
        browserLog: ['9/12 · 获取邮箱验证码', '邮箱取码 · 邮箱登录成功', '邮箱取码 · 已只读打开收信文件夹', '邮箱取码 · 已读取新邮件正文', '邮箱取码 · 已识别最新六位验证码：987654，已自动填入'] };
      return { ok: true, json: () => browserJob };
    }
    if (browserJob.id === 'test-window-2') {
      browserJob = { ...browserJob, state: 'complete', message: '已填入，未提交' };
      return { ok: true, json: () => ({ ...browserJob, browserLog: ['POST /fixture  200 · filled'] }) };
    }
    if (browserJob.id === 'test-window-1') browserJob = { ...browserJob, state: 'failed', message: '未收到步骤确认：4/15 · 等待浏览器就绪' };
    return { ok: true, json: () => ({ ...browserJob, browserLog: ['GET /fixture  200'] }) };
  }
  if (url.endsWith('/account-import-signup')) {
    const { accounts, mode } = JSON.parse(body);
    if (accounts.some(account => account.email === 'json@example.test')) return { ok: false, json: () => ({ error: '模拟提交错误' }) };
    return { ok: true, json: () => ({ jobs: accounts.map(({ email }) => ({ id: `job-${email}`, email, state: 'queued' })), duplicates: [] }) };
  }
  if (url.endsWith('/jobs/job-log')) {
    return { ok: true, json: () => ({
      id: 'job-log', email: 'existing@example.test', name: 'existing@example.test', method: 'password', state: 'complete',
      progress: { stage: 'complete', label: '账号已入池', status: 'done' }, message: '账号已加入号池',
      history: [{ stage: 'complete', label: '账号已入池', status: 'done', detail: '最后一条日志', at: new Date().toISOString() }],
    }) };
  }
  if (url.endsWith('/account-login')) {
    const { email, accountId } = JSON.parse(body);
    if (email === 'json@example.test') return { ok: false, json: () => ({ error: '模拟提交错误' }) };
    if (accountId === 'existing') {
      const job = { id: 'test', accountId: 'existing', email, name: email, signup: false, method: 'password', existing: true, state: 'complete' };
      return { ok: true, json: () => job };
    }
    const job = { id: 'test', accountId: 'test-account', email, name: email, signup: true, method: 'email', state: 'complete' };
    if (email === 'b@example.test') Object.assign(job, { state: 'code', prompt: { strategy: 'email_code' } });
    return { ok: true, json: () => job };
  }
  const data = (url.endsWith('/session') || url.endsWith('/login')) ? { authenticated: true, csrf: 'test' }
    : url.endsWith('/overview') ? { capy2api: true, native, browserTest: true, browserWindow: true, jobs: browserJob ? [browserJob] : [], pools: { registration: { limit: 1, running: 0, queued: 0, threads: [] }, login: { limit: 5, running: 0, queued: 0, threads: [] } }, accounts: [{ id: 'existing', name: '测试账号', active: 0, maxConcurrency: 2, enabled: true, ready: true, usage: { inputTokens: 999000000, outputTokens: 1000000, cachedInputTokens: 2500, failures: 1 }, email: 'existing@example.test', group: 'default', passwordSaved: false, mailboxSaved: true, jobId: 'job-log', lastLog: '账号已加入号池' }], keys: sharedKeys.map(k => ({ ...k })), groups: accountGroups, defaultGroup, settings }
    : { id: 'test', signup: true, state: 'complete' };
  return { ok: true, json: () => data };
};
