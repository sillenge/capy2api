import assert from 'node:assert/strict';
import fs from 'node:fs';
import { until } from '../gateway-fixture.mjs';
import { mailboxFixture, verificationMail } from '../mailbox-fixture.mjs';

export async function testImports({ test, request, jobUntil, completed, store, mockState }) {
  await test('iCloud 批量导入使用 App 专用密码，短用户名被拒绝后尝试完整地址', async () => {
    const email = 'icloud-friend@me.com';
    const appPassword = 'test-only-app-password';
    const attempts = [];
    const icloud = await mailboxFixture({ acceptLogin(command) {
      if (command === `LOGIN "icloud-friend" "${appPassword}"`) attempts.push('short');
      if (command === `LOGIN "${email}" "${appPassword}"`) {
        attempts.push('full');
        return true;
      }
      return false;
    } });
    const previousSessionEmail = mockState.sessionEmail;
    mockState.sessionEmail = email;
    mockState.deliverCode = () => icloud.messages.push(verificationMail(email));
    let job;
    try {
      const { value } = await request('/account-import', {
        source: `${email}----${appPassword}`, mailbox: { host: '127.0.0.1', port: icloud.port },
      }, { status: 202 });
      [job] = value.jobs;
      await completed(job.id);
      assert.deepEqual(attempts, ['short', 'full']);
      const config = store.readState(job.accountId, 'mailbox');
      assert.ok(config.sealed && !JSON.stringify(config).includes(appPassword));
      assert.deepEqual(Object.keys(config), ['sealed']);
      assert.ok(!JSON.stringify((await request('/overview')).value).includes(appPassword));
    } finally {
      mockState.deliverCode = null;
      mockState.sessionEmail = previousSessionEmail;
      await icloud.close();
      if (job) {
        await request(`/jobs/${job.id}/cancel`, {});
        await request('/accounts/batch', { action: 'delete', ids: [job.accountId] });
      }
    }
  });
  await test('批量导入完整校验，立即入池，五路排队，邮箱失败补码，取消自动推进', async () => {
    const config = { provider: 'custom', host: '127.0.0.1', port: 1 };
    const beforeJobs = (await request('/overview')).value.jobs.length;
    const beforeAccounts = store.loadPool().accounts.length;
    await request('/account-import', { source: 'batch0@example.com----password\nbroken-line', mailbox: config }, { status: 400 });
    assert.equal((await request('/overview')).value.jobs.length, beforeJobs);
    const source = Array.from({ length: 8 }, (_, index) => `batch${index}@example.com----private-batch-password`).join('\n');
    const { value } = await request('/account-import', { source, mailbox: config }, { status: 202 });
    assert.equal(value.jobs.length, 8);
    assert.equal(value.duplicates.length, 0);
    assert.equal(store.loadPool().accounts.length, beforeAccounts + 8, '批量导入应先创建账号记录');
    const ids = new Set(value.jobs.map((job) => job.id));
    const accountIds = new Set(value.jobs.map((job) => job.accountId));
    const jobs = async () => (await request('/overview')).value.jobs.filter((job) => ids.has(job.id));
    try {
      await until(async () => (await jobs()).filter((job) => job.state === 'code').length === 5);
      const current = await jobs();
      assert.equal(current.filter((job) => job.state === 'queued').length, 3);
      assert.ok(current.filter((job) => job.state === 'code').every((job) => job.message.includes('邮箱连接或认证失败')));
      assert.ok(!JSON.stringify(current).includes('private-batch-password'));
      const accountRows = store.loadPool().accounts.filter((item) => accountIds.has(item.id));
      assert.equal(accountRows.length, 8);
      assert.ok(accountRows.every((item) => item.loginStatus === 'logging'));
      const duplicate = await request('/account-import', { source: 'batch0@example.com----password', mailbox: config }, { status: 202 });
      assert.equal(duplicate.value.jobs.length, 0);
      assert.equal(duplicate.value.duplicates.length, 1);
      await request('/account-login', { email: 'batch0@example.com' }, { status: 409 });
      const queued = current.find((job) => job.state === 'queued');
      await request(`/jobs/${current.find((job) => job.state === 'code').id}/cancel`, {});
      await jobUntil(queued.id, (job) => job.state === 'code');
    } finally {
      for (const job of await jobs()) if (!['complete', 'failed', 'cancelled'].includes(job.state)) await request(`/jobs/${job.id}/cancel`, {});
      store.editPool((pool) => { pool.accounts = pool.accounts.filter((item) => !accountIds.has(item.id)); });
      for (const id of accountIds) fs.rmSync(store.accountDir(id), { recursive: true, force: true });
    }
    assert.equal(store.loadPool().accounts.length, beforeAccounts);
  });
}
