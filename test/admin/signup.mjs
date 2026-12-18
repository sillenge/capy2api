import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { until } from '../gateway-fixture.mjs';
import { mailboxFixture, verificationMail, verificationQRMail } from '../mailbox-fixture.mjs';

export async function testSignup({ test, request, jobUntil, completed, store, mockState, mailbox, jwt, base, cookie }) {
  await test('邮箱自动取码入池并保存授权，概览隐藏收信凭据', async () => {
    const credentials = { provider: 'custom', host: '127.0.0.1', port: mailbox.port, password: '  private-mailbox-password  ' };
    const previousSessionEmail = mockState.sessionEmail;
    mockState.sessionEmail = 'mailbox-friend@example.com';
    mockState.deliverCode = () => mailbox.messages.push(verificationMail('mailbox-friend@example.com'));
    let imported;
    try {
      const { value } = await request('/account-login', { email: 'mailbox-friend@example.com', mailbox: credentials }, { status: 202 });
      imported = value.accountId;
      await completed(value.id);
      const saved = store.readState(imported, 'mailbox');
      assert.ok(saved.sealed && !JSON.stringify(saved).includes(credentials.password));
      assert.equal(fs.existsSync(path.join(store.accountDir(imported), 'mailbox.json')), false);
      const overview = (await request('/overview')).value;
      assert.equal(overview.accounts.find((item) => item.id === imported).mailboxSaved, true);
      assert.ok(!JSON.stringify(overview).includes(credentials.password));
      await request('/account-login', { accountId: imported, email: 'wrong@example.com', useSavedMailbox: true }, { status: 400 });
      const { value: relogin } = await request('/account-login', { accountId: imported, email: 'mailbox-friend@example.com', useSavedMailbox: true }, { status: 202 });
      await completed(relogin.id);
      assert.equal(relogin.accountId, imported);
      assert.equal(store.loadPool().accounts.find((item) => item.id === imported).enabled, true);
      assert.ok(mailbox.commands.some((command) => command.includes('EXAMINE')));
      assert.ok(!mailbox.commands.some((command) => /(?:^| )(?:STORE|DELETE|EXPUNGE)(?: |$)/.test(command)));

      const docs = ['auth', 'device', 'mailbox'];
      const before = docs.map((name) => store.readState(imported, name));
      mockState.deliverCode = null;
      const { value: rollback } = await request('/account-login', {
        accountId: imported, email: 'mailbox-friend@example.com', mailbox: { ...credentials, port: 1, password: 'replacement-mailbox-password' },
      }, { status: 202 });
      await jobUntil(rollback.id, (job) => job.state === 'code');
      mockState.rejectEnroll = true;
      try {
        await request(`/jobs/${rollback.id}/code`, { code: '123456' });
        await until(async () => (await request(`/jobs/${rollback.id}`)).value.state === 'failed');
        assert.deepEqual(docs.map((name) => store.readState(imported, name)), before);
      } finally { mockState.rejectEnroll = false; }
    } finally {
      mockState.deliverCode = null;
      mockState.sessionEmail = previousSessionEmail;
      if (imported) {
        store.editPool((pool) => { pool.accounts = pool.accounts.filter((item) => item.id !== imported); });
        fs.rmSync(store.accountDir(imported), { recursive: true, force: true });
      }
    }
  });
  await test('iCloud 注册只读取新邮件，从二维码自动取码，验证后补资料并启用账号', async () => {
    const email = 'qr-registration@icloud.com';
    const originalEmail = mockState.sessionEmail;
    mockState.sessionEmail = email;
    mockState.signupFixture = { email, password: '  just-a-test-Capy-password  ', fields: ['first_name', 'last_name'], requests: [] };
    const mailPassword = 'a-test-app-specific-password';
    const icloud = await mailboxFixture({ acceptLogin: (command) => command === `LOGIN "qr-registration" "${mailPassword}"` });
    // A wrong QR that was already present must not stop the automatic flow.
    icloud.messages.push(verificationQRMail(email, 'link'));
    mockState.deliverCode = () => {
      icloud.messages.push(verificationQRMail('other@icloud.com', 'link'));
      icloud.messages.push(verificationQRMail(email));
    };
    let job;
    try {
      ({ value: job } = await request('/account-login', { email, signupPassword: mockState.signupFixture.password, mailbox: { host: '127.0.0.1', port: icloud.port, password: mailPassword } }, { status: 202 }));
      assert.equal(job.signup, true);
      const waiting = await jobUntil(job.id, (value) => value.state === 'profile');
      assert.deepEqual(waiting.prompt.fields, mockState.signupFixture.fields);
      assert.equal(waiting.progress.stage, 'profile_wait');
      assert.equal(waiting.progress.status, 'waiting');
      assert.equal(waiting.progress.detail, '名字、姓氏');
      assert.equal(waiting.mailScan.seen, 2);
      assert.equal(waiting.mailScan.wrongRecipient, 1);
      assert.deepEqual(waiting.history.map((step) => step.stage), [
        'queued', 'worker', 'mail_tcp', 'mail_tls', 'mail_greeting', 'mail_auth', 'mail_ready',
        'signup_init', 'signup_create', 'mail_folder', 'code_request', 'code_request', 'mail_wait',
        'mail_found', 'code_verify', 'code_verified', 'profile_wait',
      ]);
      assert.equal(store.loadPool().accounts.find((item) => item.id === job.accountId).enabled, false);
      await request(`/jobs/${job.id}/profile`, { fields: { first_name: '小明', legal_accepted: 'true' } }, { status: 400 });
      const { value: submitting } = await request(`/jobs/${job.id}/profile`, { fields: { first_name: ' 小明 ', last_name: '李' } });
      assert.equal(submitting.progress.stage, 'profile_submit');
      assert.equal(submitting.progress.detail, '名字、姓氏');
      await completed(job.id);
      const { value: finishedJob } = await request(`/jobs/${job.id}`);
      assert.match(finishedJob.message, /注册成功/);
      assert.equal(finishedJob.progress.stage, 'complete');
      assert.deepEqual(finishedJob.history.slice(-9).map((step) => step.stage), [
        'profile_saved', 'signup_done', 'session_check', 'session_token', 'account_init', 'device', 'device_done', 'commit', 'complete',
      ]);
      assert.ok(finishedJob.history.every((step, index, steps) => index === 0 || steps[index - 1].at <= step.at));
      const historyText = JSON.stringify(finishedJob.history);
      for (const secret of [mockState.signupFixture.password, mailPassword, '123456', '小明', '私密值', 'admin-auth-cookie', jwt]) {
        assert.ok(!historyText.includes(secret), 'timeline must not contain submitted values or credentials');
      }
      assert.equal((await request('/overview')).value.jobs.find((row) => row.id === job.id).history, undefined);
      assert.equal(store.readState(job.accountId, 'auth').via, 'email-signup');
      assert.equal(store.loadPool().accounts.find((item) => item.id === job.accountId).enabled, true);
      assert.deepEqual(mockState.signupFixture.requests.map(([method, uri]) => [method, uri.split('/').at(-1)]), [
        ['POST', 'sign_ups'], ['POST', 'prepare_verification'], ['POST', 'attempt_verification'], ['PATCH', 'admin_signup'],
      ]);
      assert.ok(!icloud.commands.some((command) => command === 'UID FETCH 1 (BODY.PEEK[])'));
      const visible = JSON.stringify((await request('/overview')).value);
      assert.ok(!visible.includes(mockState.signupFixture.password));
      assert.ok(!visible.includes(mailPassword));
      assert.ok(!store.rawState(job.accountId, 'auth').includes(mockState.signupFixture.password));
      assert.ok(!store.rawState('', 'pool').includes(mockState.signupFixture.password));
      const savedSignup = store.readState(job.accountId, 'mailbox');
      assert.ok(savedSignup.sealed);
      assert.ok(!JSON.stringify(savedSignup).includes(mockState.signupFixture.password));
      assert.ok(!store.rawState(job.accountId, 'mailbox').includes(mockState.signupFixture.password));
      await request('/account-login', { accountId: job.accountId, email, signupPassword: mockState.signupFixture.password }, { status: 400 });
    } finally {
      if (job) {
        await request(`/jobs/${job.id}/cancel`, {});
        await request('/accounts/batch', { action: 'delete', ids: [job.accountId] });
      }
      mockState.deliverCode = null;
      mockState.signupFixture = null;
      mockState.sessionEmail = originalEmail;
      await icloud.close();
    }
  });
  await test('链接二维码仅管理员可预览，错误手动码可重试，完成后清除图片', async () => {
    const email = 'link-registration@example.com';
    const originalEmail = mockState.sessionEmail;
    mockState.sessionEmail = email;
    mockState.signupFixture = { email, password: 'test-only-registration-pass', requests: [] };
    mockState.deliverCode = () => mailbox.messages.push(verificationQRMail(email, 'link'));
    let job;
    try {
      ({ value: job } = await request('/account-login', { email, signupPassword: mockState.signupFixture.password,
        mailbox: { host: '127.0.0.1', port: mailbox.port, password: 'test-mailbox-authorization' } }, { status: 202 }));
      const prompt = await jobUntil(job.id, (value) => value.state === 'code');
      assert.equal(prompt.prompt.hasQr, true);
      assert.equal(mockState.signupFixture.requests.length, 2, '二维码里的链接不能作为验证码提交');
      const route = `/jobs/${job.id}/qr`;
      await request(route, undefined, { status: 401, headers: { cookie: '' } });
      const response = await fetch(`${base}/admin/api${route}`, { headers: { cookie } });
      assert.equal(response.status, 200);
      assert.equal(response.headers.get('cache-control'), 'no-store');
      assert.equal(response.headers.get('content-type'), 'image/png');
      assert.deepEqual(Buffer.from(await response.arrayBuffer()), fs.readFileSync(new URL('../fixtures/capy-link-qr.png', import.meta.url)));
      const { value: verifying } = await request(`/jobs/${job.id}/code`, { code: 'wrong-manual-otp' });
      assert.equal(verifying.progress.stage, 'code_verify');
      const retry = await jobUntil(job.id, (value) => value.state === 'code' && value.prompt.attempt === 2 && value.prompt.hasQr);
      assert.match(retry.progress.detail, /第 2\/3 次/);
      assert.ok(retry.history.some((step) => step.stage === 'code_verify' && step.status === 'warning'));
      assert.ok(!JSON.stringify(retry).includes('wrong-manual-otp'));
      await request(`/jobs/${job.id}/code`, { code: '123456' });
      await completed(job.id);
      await request(route, undefined, { status: 404 });
    } finally {
      if (job) {
        await request(`/jobs/${job.id}/cancel`, {});
        await request('/accounts/batch', { action: 'delete', ids: [job.accountId] });
      }
      mockState.deliverCode = null;
      mockState.signupFixture = null;
      mockState.sessionEmail = originalEmail;
    }
  });
  await test('注册遇到人机验证会提示官网完成，不会尝试绕过或显示上游原始错误', async () => {
    mockState.signupFixture = { email: 'captcha-registration@example.com', password: 'must-not-leak', requests: [], captcha: true };
    let job;
    try {
      ({ value: job } = await request('/account-login', { email: mockState.signupFixture.email, signupPassword: mockState.signupFixture.password }, { status: 202 }));
      const failed = await until(async () => {
        const { value } = await request(`/jobs/${job.id}`);
        return value.state === 'failed' && value;
      });
      assert.match(failed.message, /Capy 官网/);
      assert.ok(!failed.message.includes(mockState.signupFixture.password));
      assert.equal(failed.progress.stage, 'signup_create');
      assert.equal(failed.progress.status, 'failed');
      assert.match(failed.progress.detail, /人机验证/);
      assert.ok(!failed.history.some((step) => step.stage === 'code_request'));
      assert.equal(mockState.signupFixture.requests.length, 1);
      assert.equal(store.loadPool().accounts.find((item) => item.id === job.accountId).enabled, false);
    } finally {
      if (job) await request('/accounts/batch', { action: 'delete', ids: [job.accountId] });
      mockState.signupFixture = null;
    }
  });
}
