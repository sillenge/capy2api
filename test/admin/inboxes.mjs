import assert from 'node:assert/strict';
import fs from 'node:fs';
import { until } from '../gateway-fixture.mjs';
import { mailboxFixture, verificationMail, verificationQRMail } from '../mailbox-fixture.mjs';

export async function testInboxes({ test, request, store, base, cookie, csrf }) {
  const startMailboxTest = async (input, signal) => {
    const response = await fetch(`${base}/admin/api/mailbox-test`, {
      method: 'POST', signal,
      headers: { 'content-type': 'application/json', 'x-capy-admin': '1', cookie, 'x-csrf-token': csrf },
      body: JSON.stringify(input),
    });
    assert.equal(response.status, 200);
    assert.match(response.headers.get('content-type'), /^application\/x-ndjson/);
    assert.equal(response.headers.get('cache-control'), 'no-store');
    return response;
  };
  await test('管理会话记住邮箱、复用时禁止改写服务地址，新邮件通知不读取内容，移除后失效', async () => {
    const secret = 'temporary-inbox-password';
    const email = 'remember@example.test';
    const mb = await mailboxFixture({ acceptLogin: command => command.endsWith(`"${secret}"`) });
    const run = async input => {
      const text = await (await startMailboxTest(input)).text();
      assert.ok(!text.includes(secret));
      return JSON.parse(text.trim().split('\n').at(-1));
    };
    try {
      const mailbox = { host: '127.0.0.1', port: mb.port, password: secret };
      const initial = await run({ mode: 'index', email, mailbox, remember: true });
      assert.equal(initial.type, 'complete');
      const { inboxId } = initial;
      assert.ok(inboxId);
      const profiles = (await request('/inboxes')).value;
      assert.equal(profiles.length, 1);
      assert.equal(profiles[0].inboxId, inboxId);
      assert.equal(profiles[0].user, email);
      assert.ok(!JSON.stringify(profiles).includes(secret));
      assert.equal((await run({ mode: 'index', inboxId })).inboxId, inboxId);
      await request('/mailbox-test', { mode: 'index', inboxId, mailbox: { host: 'example.test' } }, { status: 400 });
      await request('/mailbox-test', { mode: 'wait', inboxId }, { status: 400 });
      mb.messages.push(Buffer.from('Subject: private-subject\r\n\r\nprivate-content'));
      const arrival = await run({ mode: 'notify', inboxId });
      assert.deepEqual(Object.keys(arrival).sort(), ['message', 'type']);
      assert.match(arrival.message, /有新邮件/);
      assert.ok(!mb.commands.some(command => /FETCH|SEARCH/.test(command)));
      await request(`/inboxes/${inboxId}/forget`, {});
      assert.deepEqual((await request('/inboxes')).value, []);
      await request('/mailbox-test', { mode: 'index', inboxId }, { status: 409 });
    } finally { await mb.close(); }
  });
  await test('邮箱接码测试验证权限并区分 TLS、IMAP 认证及文件夹阶段', async () => {
    const mb = await mailboxFixture({ acceptLogin: (command) => command.endsWith('"valid-app-password"'), acceptFolder: (command) => command === 'EXAMINE "INBOX"' });
    const input = { email: 'diagnostics@icloud.com', mode: 'connect', mailbox: { host: '127.0.0.1', port: mb.port, password: 'valid-app-password' } };
    const run = async (properties = {}) => (await (await startMailboxTest({ ...input, mailbox: { ...input.mailbox, ...properties } })).text()).trim().split('\n').map((line) => JSON.parse(line));
    try {
      await request('/mailbox-test', input, { status: 401, headers: { cookie: '' } });
      await request('/mailbox-test', input, { status: 403, headers: { 'x-csrf-token': '' } });
      await request('/mailbox-test', { ...input, email: 'invalid' }, { status: 400 });
      const good = await run();
      assert.deepEqual(good.slice(0, -1).map((event) => event.stage), ['tcp', 'tls', 'greeting', 'auth', 'folder']);
      assert.equal(good.at(-1).type, 'complete');
      assert.ok(!mb.commands.some((command) => command.startsWith('UID ')));
      const badAuth = (await run({ password: 'invalid-app-password' })).at(-1);
      assert.equal(badAuth.type, 'error');
      assert.equal(badAuth.stage, 'auth');
      assert.doesNotMatch(badAuth.message, /invalid-app-password/);
      const badFolder = (await run({ folders: 'INBOX,Missing' })).at(-1);
      assert.equal(badFolder.type, 'error');
      assert.equal(badFolder.stage, 'folder');
      assert.equal(badFolder.folder, 'Missing');
    } finally { await mb.close(); }
  });
  await test('接码测试实时等待新邮件、说明跳过原因并返回二维码，不创建账号或任务', async () => {
    const email = 'diagnostics-qr@icloud.com';
    const mb = await mailboxFixture();
    const input = { email, mode: 'wait', mailbox: { host: '127.0.0.1', port: mb.port, password: 'diagnostic-secret' } };
    const oldAccounts = store.loadPool().accounts.length;
    const oldJobs = (await request('/overview')).value.jobs.length;
    const controller = new AbortController();
    const watchdog = setTimeout(() => controller.abort(), 12000);
    mb.messages.push(verificationMail(email, '999999'));
    try {
      const response = await startMailboxTest(input, controller.signal);
      const stream = response.body.pipeThrough(new TextDecoderStream());
      let pending = '';
      const events = [];
      for await (const chunk of stream) {
        const lines = (pending + chunk).split('\n');
        pending = lines.pop();
        for (const line of lines) {
          const event = JSON.parse(line);
          events.push(event);
          if (event.type === 'ready') {
            mb.messages.push(verificationMail('different@icloud.com'));
            mb.messages.push(Buffer.from(`From: friend@example.com\r\nTo: ${email}\r\nSubject: unrelated\r\n\r\nhello`));
            mb.messages.push(verificationMail(email, 'not_a_code'));
            mb.messages.push(verificationQRMail(email));
          }
        }
      }
      assert.ok(!pending);
      const scan = events.find((event) => event.type === 'scan');
      assert.equal(scan.scan.seen, 4);
      assert.equal(scan.scan.wrongRecipient, 1);
      assert.equal(scan.scan.notVerification, 1);
      assert.equal(scan.scan.noCode, 1);
      const result = events.at(-1);
      assert.equal(result.type, 'complete');
      assert.equal(result.code, '123456');
      assert.equal(result.folder, 'INBOX');
      assert.equal(result.qrType, 'image/png');
      assert.deepEqual(Buffer.from(result.qr, 'base64'), fs.readFileSync(new URL('../fixtures/capy-otp-qr.png', import.meta.url)));
      assert.ok(!mb.commands.includes('UID FETCH 1 (BODY.PEEK[])'));
      assert.ok(!JSON.stringify(events).includes(input.mailbox.password));
      assert.equal(store.loadPool().accounts.length, oldAccounts);
      const overview = (await request('/overview')).value;
      assert.equal(overview.jobs.length, oldJobs);
      assert.ok(!JSON.stringify(overview).includes(email));
    } finally {
      clearTimeout(watchdog);
      controller.abort();
      await mb.close();
    }
  });
  await test('中止邮箱接码测试会及时关闭等待中的 IMAP 连接', async () => {
    const mb = await mailboxFixture();
    const input = { email: 'cancel-diagnostics@icloud.com', mode: 'wait', mailbox: { host: '127.0.0.1', port: mb.port, password: 'fixture-password' } };
    const controller = new AbortController();
    const watchdog = setTimeout(() => controller.abort(), 8000);
    try {
      const response = await startMailboxTest(input, controller.signal);
      const reader = response.body.getReader();
      const decoder = new TextDecoder();
      let buffer = '';
      while (!buffer.includes('"type":"ready"')) {
        const { value, done } = await reader.read();
        assert.equal(done, false, buffer);
        buffer += decoder.decode(value, { stream: true });
      }
      assert.equal(mb.connectionCount, 1);
      controller.abort();
      await until(() => mb.connectionCount === 0, 3000);
      reader.releaseLock();
    } finally {
      clearTimeout(watchdog);
      controller.abort();
      await mb.close();
    }
  });
}
