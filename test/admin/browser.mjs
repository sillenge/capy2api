import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { until } from '../gateway-fixture.mjs';
import { verificationMail, mailboxFixture } from '../mailbox-fixture.mjs';

export async function testBrowser({ test, request, jobUntil, store, gateway, browserTest, browserSignup, base, cookie, csrf, mailbox, password }) {
  await test('浏览器测试强制鉴权、要求明确指定测试类型，默认禁用', async () => {
    const input = { email: 'demo@example.test' };
    await request('/browser-test', input, { status: 403, headers: { 'x-csrf-token': '' } });
    await request('/browser-test', { email: 'not-a-fixture@example.com' }, { status: 400 });
    await request('/browser-test', input, { status: 400 });
    await request('/browser-test', { ...input, mode: 'cli' }, { status: 400 });
    await request('/browser-test', { target: 'preview', mode: 'unknown' }, { status: 400 });
    await request('/browser-test', { target: 'capy' }, { status: 400 });
    await request('/browser-test', { ...input, target: 'capy' }, { status: 400 });
    await request('/browser-test', { ...input, target: 'preview' }, { status: 400 });
    await request('/browser-test', { target: 'https://example.test/' }, { status: 400 });
    await request('/browser-test', { target: 'signup', ...input }, { status: 400 });
    await request('/browser-test', { target: 'preview', inboxId: 'unused' }, { status: 400 });
    await request('/jobs/missing/mail-code', undefined, { status: 409 });
    await request('/browser-test', { target: 'signup', ...input, signupPassword: '  ' }, { status: 400 });
    for (const target of ['', 'capy', 'preview']) {
      await request('/browser-test', { target, signupPassword: 'unexpected' }, { status: 400 });
    }
    if (!browserTest) {
      await request('/browser-test', { target: 'preview' }, { status: 409 });
    }
    if (!(await request('/overview')).value.browserWindow) {
      await request('/browser-test', { target: 'preview', mode: 'window' }, { status: 409 });
    }
  });
  if (browserSignup) await test('直达注册页，慢资源未完成时填写对话框，Continue 只点一次并离线填入测试码', async () => {
    const { input, visits, navigations, dialogDelay, finishLoad, showCode } = browserSignup;
    const mail = async payload => {
      const response = await fetch(`${base}/admin/api/mailbox-test`, {
        method: 'POST', signal: AbortSignal.timeout(10000),
        headers: { 'content-type': 'application/json', 'x-capy-admin': '1', cookie, 'x-csrf-token': csrf },
        body: JSON.stringify(payload),
      });
      assert.equal(response.headers.get('cache-control'), 'no-store');
      assert.equal(response.status, 200);
      const result = JSON.parse((await response.text()).trim().split('\n').at(-1));
      assert.equal(result.type, 'complete', result.message);
      return result;
    };
    mailbox.messages.push(verificationMail(input.email, '654321'));
    const { inboxId } = await mail({ mode: 'index', remember: true, email: input.email,
      mailbox: { host: '127.0.0.1', port: mailbox.port, password: 'local-mailbox-test' } });
    assert.ok(inboxId);
    await request('/browser-test', { ...input, email: 'other@example.test', inboxId }, { status: 400 });
    const { value: job } = await request('/browser-test', { ...input, inboxId }, { status: 202 });
    const lookup = `/jobs/${job.id}/mail-code`;
    assert.equal(job.browserSignup, true);
    const send = (code, status) => request(`/jobs/${job.id}/code`, { code }, { status });
    try {
      await until(() => visits.includes('/clicked'), 10000 + dialogDelay);
      assert.equal(navigations[0].referer, undefined);
      assert.equal(navigations[0]['sec-fetch-dest'], 'document');
    } finally {
      finishLoad();
    }
    await jobUntil(job.id, j => j.progress.stage === 'browser_code_request');
    await delay(700); // The first button is still enabled and no OTP field exists yet.
    await send('111111', 409);
    await request(lookup, undefined, { status: 409 });
    // Delivery precedes the OTP field. A mailbox refresh must not hide these messages.
    mailbox.messages.push(verificationMail(input.email, '345678'), verificationMail(input.email, '987654'),
      verificationMail('other@example.test', '222222'));
    await mail({ mode: 'index', inboxId });
    const commands = mailbox.commands.length;
    showCode();
    // Polling task details never starts IMAP. The result must already be ready
    // before the first call to the code endpoint.
    const pending = await jobUntil(job.id, j => j.browserMailReady);
    assert.equal(pending.prompt.strategy, 'email_code');
    assert.deepEqual(visits, ['/sign-up', '/clicked']);
    const diagnosticOrder = [/等待主进程回复六位测试码/, /正在连接 IMAP/, /正在验证 IMAP/, /邮箱登录成功/, /已只读打开/, /已读取新邮件正文/, /已识别最新六位验证码/];
    let logIndex = -1;
    for (const pattern of diagnosticOrder) {
      const next = pending.browserLog.findIndex(line => pattern.test(line));
      assert.ok(next > logIndex, `missing or out of order: ${pattern} in ${pending.browserLog.join('\n')}`);
      logIndex = next;
    }
    const { value: result, response } = await request(lookup);
    assert.equal(response.headers.get('cache-control'), 'no-store');
    assert.equal(result.code, '987654');
    assert.equal(mailbox.commands.slice(commands).filter(command => command === 'LOGIN').length, 1);
    assert.ok(!mailbox.commands.slice(commands).some(command => command.startsWith('UID FETCH 1 ')), 'do not read mail at or before the snapshot');
    await request(lookup, undefined, { status: 401, headers: { cookie: '' } });
    const { response: login } = await request('/login', { password }, { headers: { cookie: '' } });
    const otherCookie = login.headers.get('set-cookie').split(';')[0];
    await request(lookup, undefined, { status: 409, headers: { cookie: otherCookie } });
    const { value: foreign } = await request(`/jobs/${job.id}`, undefined, { headers: { cookie: otherCookie } });
    assert.equal(foreign.browserMailReady, undefined);
    await send('12abc3', 400);
    await send('012345', 200);
    await send('012345', 409);
    const done = await jobUntil(job.id, j => j.state === 'complete');
    assert.equal(done.cleanupStatus, 'succeeded');
    assert.equal(done.simulationStatus, undefined);
    assert.deepEqual(visits, ['/sign-up', '/clicked']);
    assert.deepEqual(done.history.slice(6, -2).map(s => s.stage), ['signup', 'form', 'next', 'code_request', 'code_received', 'code_filled'].map(s => `browser_${s}`));
    await request(lookup, undefined, { status: 409 });
    await request(`/inboxes/${inboxId}/forget`, {});
    mailbox.messages.length = 0;
    for (const value of [input.email, '中文123!', '012345', '987654']) {
      assert.ok(!JSON.stringify([job, pending, done]).includes(value) && !gateway.output.includes(value));
    }
    assert.equal(store.loadPool().accounts.length, 0);
  });
  if (browserSignup) await test('邮箱拒绝登录时在任务日志中报告失败，仍可手动回复测试码', async () => {
    const { input } = browserSignup;
    let acceptLogin = true;
    const rejected = await mailboxFixture({ acceptLogin: () => acceptLogin });
    try {
      const connected = await fetch(`${base}/admin/api/mailbox-test`, {
        method: 'POST', signal: AbortSignal.timeout(10000),
        headers: { 'content-type': 'application/json', 'x-capy-admin': '1', cookie, 'x-csrf-token': csrf },
        body: JSON.stringify({ mode: 'index', remember: true, email: input.email,
          mailbox: { host: '127.0.0.1', port: rejected.port, password: 'fixture-mailbox-password' } }),
      });
      assert.equal(connected.status, 200);
      const { inboxId } = JSON.parse((await connected.text()).trim().split('\n').at(-1));
      assert.ok(inboxId);
      acceptLogin = false;
      const commands = rejected.commands.length;
      const { value: job } = await request('/browser-test', { ...input, inboxId }, { status: 202 });
      const pending = await jobUntil(job.id, j => j.browserLog?.some(line => /邮箱登录失败/.test(line)));
      assert.equal(pending.state, 'code');
      assert.equal(pending.browserMailReady, undefined);
      assert.ok(pending.browserLog.some(line => /正在验证 IMAP/.test(line)));
      assert.ok(!pending.browserLog.some(line => /邮箱登录成功|已读取新邮件/.test(line)));
      assert.ok(!rejected.commands.slice(commands).some(command => command.startsWith('EXAMINE ')));
      await request(`/jobs/${job.id}/mail-code`, undefined, { status: 409 });
      await request(`/jobs/${job.id}/code`, { code: '012345' });
      const done = await jobUntil(job.id, j => j.state === 'complete');
      assert.ok(done.browserLog.some(line => /邮箱登录失败/.test(line)));
      assert.ok(!JSON.stringify(done).includes('fixture-mailbox-password'));
      await request(`/inboxes/${inboxId}/forget`, {});
    } finally {
      await rejected.close();
    }
  });
  if (browserSignup) await test('分格验证码填入后停止并回收，不触发第二次提交', async () => {
    browserSignup.splitCode();
    const before = browserSignup.visits.length;
    const { value: job } = await request('/browser-test', browserSignup.input, { status: 202 });
    await jobUntil(job.id, j => j.state === 'code');
    await request(`/jobs/${job.id}/code`, { code: '012345' });
    const done = await jobUntil(job.id, j => j.state === 'complete');
    assert.match(done.message, /离线填入/);
    assert.equal(done.cleanupStatus, 'succeeded');
    assert.deepEqual(browserSignup.visits.slice(before), ['/sign-up', '/clicked']);
  });
  if (browserSignup) await test('官网注册测试可以在等待验证码时取消，取消后不再接收回复', async () => {
    const { value: job } = await request('/browser-test', browserSignup.input, { status: 202 });
    await jobUntil(job.id, j => j.state === 'code');
    await request(`/jobs/${job.id}/cancel`, {});
    await request(`/jobs/${job.id}/code`, { code: '012345' }, { status: 409 });
    const { value: done } = await request(`/jobs/${job.id}`);
    assert.equal(done.state, 'cancelled');
    assert.equal(done.prompt, null);
    assert.equal(done.cleanupStatus, 'succeeded');
    assert.equal(store.loadPool().accounts.length, 0);
  });
  if (browserSignup) await test('注册页返回 HTTP 错误，即使存在注册表单也停止测试', async () => {
    browserSignup.failSignup();
    const before = browserSignup.visits.length;
    const { value: job } = await request('/browser-test', browserSignup.input, { status: 202 });
    const failed = await until(async () => {
      const { value } = await request(`/jobs/${job.id}`);
      return value.state === 'failed' && value;
    });
    assert.match(failed.message, /官网页面加载失败/);
    assert.equal(failed.cleanupStatus, 'succeeded');
    assert.deepEqual(browserSignup.visits.slice(before), ['/sign-up']);
  });
  if (browserTest) await test('真实无头浏览器与独立插件：双向事件、取消、清理，不污染号池', async () => {
    const input = { target: 'preview' };
    const root = path.join(store.POOL_DIR, 'ant-temporary');
    const start = async () => (await request('/browser-test', input, {status: 202})).value;
    const cancelled = await start();
    await request('/browser-test', input, {status:409});
    await jobUntil(cancelled.id, job => job.history.some(s => s.stage === 'browser_created' && s.status === 'done'));
    await request(`/jobs/${cancelled.id}/cancel`, {});
    const after = (await request(`/jobs/${cancelled.id}`)).value;
    assert.equal(after.state, 'cancelled');
    assert.equal(after.cleanupStatus, 'succeeded');
    assert.deepEqual(fs.readdirSync(root), ['app-instance.lock']);
  });
  if (browserTest) await test('分步演示仅填写模拟验证码，不提交、不导入、不记录表单内容', async () => {
    const { value: job } = await request('/browser-test', { target: 'preview', mode: 'cli' }, { status: 202 });
    const detail = await jobUntil(job.id, j => j.state === 'complete');
    assert.ok(detail.preview && !detail.browserSignup && !detail.accountId && !detail.email);
    assert.equal(detail.simulationStatus, 'code_filled');
    assert.equal(detail.cleanupStatus, 'succeeded');
    assert.match(detail.message, /未点击第二次 Continue/);
    const stages = ['home', 'signin', 'signup', 'email', 'password', 'next', 'challenge', 'inbox', 'filled'];
    assert.deepEqual(detail.history.map(s => s.stage), ['queued', ...[
      'worker', 'accepted', 'ant', 'created', 'ready', ...stages, 'cleanup', 'complete',
    ].map(s => `browser_${s}`)]);
    for (const [i, step] of detail.history.slice(2, -1).entries()) {
      assert.equal(step.status, 'done');
      assert.ok(step.label.startsWith(`${i + 1}/14 · `));
    }
    assert.equal(detail.mode, 'cli');
    assert.ok(detail.browserLog.some(line => line.includes('GET  /fixture  200')));
    assert.ok(gateway.output.includes(`[ant-browser] ${job.id}`) && gateway.output.includes('POST /fixture  200 · filled'));
    assert.ok(!JSON.stringify(detail).includes(browserTest.server));
    assert.deepEqual(detail.browserLog.flatMap(line => line.match(/POST \/fixture  200 · (\w+)/)?.slice(1) || []), stages);
    assert.doesNotMatch(detail.browserLog.join('\n'), /@|https:|\b\d{6}\b/);
    assert.equal(store.loadPool().accounts.length, 0);
    assert.deepEqual(fs.readdirSync(path.join(store.POOL_DIR, 'ant-temporary')), ['app-instance.lock']);
  });
  if (browserTest && process.env.CAPY_TEST_WINDOW === '1') await test('分步演示窗口停在验证码页，可取消并清理', async () => {
    const { value: job } = await request('/browser-test', { target: 'preview', mode: 'window' }, { status: 202 });
    await jobUntil(job.id, j => j.history.some(s => s.stage === 'browser_signup' && s.status === 'done'));
    const live = await jobUntil(job.id, j => j.progress.stage === 'browser_review');
    assert.equal(live.state, 'working');
    assert.equal(live.mode, 'window');
    assert.ok(live.browserLog.some(line => line.includes('POST /fixture  200 · filled')));
    assert.ok(!gateway.output.includes(job.id));
    assert.equal(live.simulationStatus, 'code_filled');
    await request(`/jobs/${job.id}/cancel`, {});
    const after = (await request(`/jobs/${job.id}`)).value;
    assert.equal(after.state, 'cancelled');
    assert.equal(after.cleanupStatus, 'succeeded');
    assert.equal(after.simulationStatus, 'code_filled');
    assert.deepEqual(fs.readdirSync(path.join(store.POOL_DIR, 'ant-temporary')), ['app-instance.lock']);
  });
  if (browserTest) await test('损坏租约时分步演示失败，不误报回收成功，不删除其他目录', async () => {
    const root = path.join(store.POOL_DIR, 'ant-temporary');
    const lease = path.join(root, '.ant-temporary-v1');
    const sentinel = path.join(root, 'job-unmanaged');
    fs.mkdirSync(sentinel, { mode: 0o700 });
    fs.writeFileSync(lease, 'invalid', { flag: 'wx' });
    const { value: job } = await request('/browser-test', { target: 'preview' }, { status: 202 });
    const failed = await until(async () => {
      const { value } = await request(`/jobs/${job.id}`);
      return value.state === 'failed' && value;
    });
    assert.equal(failed.simulationStatus, 'failed');
    assert.equal(failed.cleanupStatus, 'failed');
    const failure = failed.history.find(step => step.status === 'failed');
    assert.equal(failure.stage, 'browser_created');
    assert.match(failure.detail, /3\/14 · 创建临时实例/);
    assert.equal(failed.history.at(-2).status, 'warning');
    assert.equal(failed.history.at(-1).stage, 'browser_end');
    assert.equal(fs.readFileSync(lease, 'utf8'), 'invalid');
    assert.equal(store.loadPool().accounts.length, 0);
    fs.rmdirSync(sentinel);
    fs.unlinkSync(lease);
  });
}
