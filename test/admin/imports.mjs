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
      // Batch-imported mailboxes are reused by the mailbox management tab.
      const profiles = (await request('/mailbox-profiles')).value;
      assert.equal(profiles.filter(profile => profile.user.startsWith('batch')).length, 8);
      assert.ok(profiles.every(profile => !JSON.stringify(profile).includes('private-batch-password')));
      const queued = current.find((job) => job.state === 'queued');
      await request(`/jobs/${current.find((job) => job.state === 'code').id}/cancel`, {});
      await jobUntil(queued.id, (job) => job.state === 'code');
    } finally {
      for (const job of await jobs()) if (!['complete', 'failed', 'cancelled'].includes(job.state)) await request(`/jobs/${job.id}/cancel`, {});
      await request('/mailbox-profiles/remove', { users: Array.from({ length: 8 }, (_, index) => `batch${index}@example.com`) });
      store.editPool((pool) => { pool.accounts = pool.accounts.filter((item) => !accountIds.has(item.id)); });
      for (const id of accountIds) fs.rmSync(store.accountDir(id), { recursive: true, force: true });
    }
    assert.equal(store.loadPool().accounts.length, beforeAccounts);
  });
  await test('批量登录池并发可调，账号行带日志速览，池预览只列出运行中的线程', async () => {
    const overview = (await request('/overview')).value;
    const oldSettings = overview.settings;
    await request('/settings', {
      heartbeatIntervalSeconds: oldSettings.heartbeatIntervalSeconds,
      developerMode: oldSettings.developerMode,
      loginConcurrency: 2, registrationConcurrency: oldSettings.registrationConcurrency,
    });
    const config = { provider: 'custom', host: '127.0.0.1', port: 1 };
    const source = Array.from({ length: 4 }, (_, index) => `pool${index}@example.com----pw`).join('\n');
    const { value } = await request('/account-import', { source, mailbox: config }, { status: 202 });
    const ids = new Set(value.jobs.map(job => job.id));
    const accountIds = new Set(value.jobs.map(job => job.accountId));
    const jobs = async () => (await request('/overview')).value.jobs.filter(job => ids.has(job.id));
    try {
      await until(async () => (await jobs()).filter(job => job.state === 'code').length === 2);
      const running = await jobs();
      assert.equal(running.filter(job => job.state === 'code').length, 2);
      assert.equal(running.filter(job => job.state === 'queued').length, 2);
      const view = (await request('/overview')).value;
      assert.equal(view.pools.login.limit, 2);
      assert.equal(view.pools.login.running, 2);
      assert.equal(view.pools.login.queued, 2);
      assert.ok(view.pools.login.threads.every(thread => thread.email.startsWith('pool') && thread.progress.label));
      assert.ok(view.pools.registration.running === 0);
      const accountRows = view.accounts.filter(row => accountIds.has(row.id));
      assert.equal(accountRows.length, 4);
      assert.ok(accountRows.every(row => row.jobId && row.lastLog));
    } finally {
      for (const job of await jobs()) if (!['complete', 'failed', 'cancelled'].includes(job.state)) await request(`/jobs/${job.id}/cancel`, {});
      await request('/mailbox-profiles/remove', { users: Array.from({ length: 8 }, (_, index) => `batch${index}@example.com`) });
      store.editPool((pool) => { pool.accounts = pool.accounts.filter((item) => !accountIds.has(item.id)); });
      for (const id of accountIds) fs.rmSync(store.accountDir(id), { recursive: true, force: true });
      await request('/settings', {
        heartbeatIntervalSeconds: oldSettings.heartbeatIntervalSeconds,
        developerMode: oldSettings.developerMode,
        loginConcurrency: oldSettings.loginConcurrency,
        registrationConcurrency: oldSettings.registrationConcurrency,
      });
    }
  });

  await test('批量注册复用 Outlook 邮箱信息到邮箱管理，并校验无效 Client ID', async () => {
    const client = '00000000-abcd-0000-abcd-111111111111';
    const email = 'reuse-signup@outlook.com';
    const previousFixture = mockState.signupFixture;
    mockState.signupFixture = { email, password: 'reuse-signup-password', requests: [] };
    let job;
    try {
      await request('/account-import-signup', {
        mode: 'api',
        accounts: [{ email, signupPassword: 'reuse-signup-password', mailbox: { provider: 'outlook', clientId: 'not-a-client' } }],
      }, { status: 400 });
      const { value } = await request('/account-import-signup', {
        mode: 'api',
        accounts: [{ email, signupPassword: 'reuse-signup-password', mailbox: { provider: 'outlook', clientId: client } }],
      }, { status: 202 });
      [job] = value.jobs;
      const profile = (await request('/mailbox-profiles')).value.find(item => item.user === email);
      assert.ok(profile, 'batch signup mailbox was not reused');
      assert.equal(profile.provider, 'outlook');
      assert.equal(profile.clientId, client);
      assert.equal(profile.hasRefreshToken, false);
    } finally {
      mockState.signupFixture = previousFixture;
      if (job) {
        await request(`/jobs/${job.id}/cancel`, {});
        await request('/mailbox-profiles/remove', { users: [email] });
        await request('/accounts/batch', { action: 'delete', ids: [job.accountId] });
      }
    }
  });

  await test('批量导入并发线程数立即生效且最多 16', async () => {
    const settings = (await request('/overview')).value.settings;
    let job;
    try {
      const { value } = await request('/account-import', {
        source: 'threads@example.com----pw',
        mailbox: { provider: 'custom', host: '127.0.0.1', port: 1 },
        concurrency: 4,
      }, { status: 202 });
      [job] = value.jobs;
      assert.equal(job.state, 'working');
      assert.equal((await request('/overview')).value.settings.loginConcurrency, 4);
      await request('/account-import', { source: 'threads2@example.com----pw', concurrency: 17 }, { status: 400 });
      await request('/settings', {
        heartbeatIntervalSeconds: settings.heartbeatIntervalSeconds,
        developerMode: settings.developerMode,
        loginConcurrency: 17,
      }, { status: 400 });
      assert.equal((await request('/overview')).value.settings.loginConcurrency, 4);
    } finally {
      if (job) {
        await request(`/jobs/${job.id}/cancel`, {});
        await request('/mailbox-profiles/remove', { users: ['threads@example.com', 'threads2@example.com'] });
        await request('/accounts/batch', { action: 'delete', ids: [job.accountId] });
      }
      await request('/settings', {
        heartbeatIntervalSeconds: settings.heartbeatIntervalSeconds,
        developerMode: settings.developerMode,
        loginConcurrency: settings.loginConcurrency,
        registrationConcurrency: settings.registrationConcurrency,
      });
    }
  });

  await test('账号分组：导入选择分组、批量移动与密钥分组约束', async () => {
    const before = (await request('/overview')).value;
    const groups = before.groups;
    const defaultGroup = before.defaultGroup;
    let job;
    let sharedKey;
    let boundKey;
    const cleanup = async () => {
      // Delete bound keys before their account; account deletion also removes them.
      for (const key of [sharedKey, boundKey]) if (key) await request(`/keys/${key.id}/delete`, {});
      if (job) {
        await request(`/jobs/${job.id}/cancel`, {});
        await request('/mailbox-profiles/remove', { users: ['group-one@example.com'] });
        await request('/accounts/batch', { action: 'delete', ids: [job.accountId] });
      }
      await request('/account-groups', { groups, defaultGroup });
    };
    try {
      await request('/account-groups', { groups: [...groups, 'vip'], defaultGroup });
      const { value } = await request('/account-import', {
        source: 'group-one@example.com----pw',
        mailbox: { provider: 'custom', host: '127.0.0.1', port: 1 },
        group: 'vip',
      }, { status: 202 });
      [job] = value.jobs;
      let overview = (await request('/overview')).value;
      const account = overview.accounts.find((item) => item.email === 'group-one@example.com');
      assert.equal(account.group, 'vip');
      assert.deepEqual(overview.groups, [...groups, 'vip']);
      sharedKey = (await request('/keys', {
        name: 'shared-vip', group: 'vip', maxConcurrency: 1, rpm: 10,
      }, { status: 201 })).value;
      boundKey = (await request('/keys', {
        name: 'bound-vip', accountId: account.id, group: defaultGroup, maxConcurrency: 1, rpm: 10,
      }, { status: 201 })).value;
      overview = (await request('/overview')).value;
      assert.equal(overview.keys.find((key) => key.id === sharedKey.id).group, 'vip');
      assert.equal(overview.keys.find((key) => key.id === boundKey.id).group, 'vip');
      await request('/accounts/move', { ids: [account.id], group: defaultGroup });
      overview = (await request('/overview')).value;
      assert.equal(overview.accounts.find((item) => item.id === account.id).group, defaultGroup);
      assert.equal(overview.keys.find((key) => key.id === boundKey.id).group, defaultGroup);
      assert.equal(overview.keys.find((key) => key.id === sharedKey.id).group, 'vip');
      await request('/keys', { name: 'bad', group: 'missing', maxConcurrency: 1, rpm: 10 }, { status: 400 });
      await request('/accounts/move', { ids: [account.id], group: 'missing' }, { status: 400 });
      await request('/account-groups', { groups: [], defaultGroup }, { status: 400 });
      await request('/account-groups', { groups: ['a'], defaultGroup: 'b' }, { status: 400 });
      const refreshed = (await request('/overview')).value;
      assert.equal(refreshed.defaultGroup, defaultGroup);
      assert.deepEqual(refreshed.groups, [...groups, 'vip']);

      // 删除分组：账号和共享密钥整体移动到目标分组
      await request('/accounts/move', { ids: [account.id], group: 'vip' });
      let removal = await request('/account-groups/delete', { group: 'vip', mode: 'move', targetGroup: defaultGroup });
      assert.deepEqual(removal.value.groups, groups);
      assert.equal(removal.value.moved, 1);
      assert.equal(removal.value.deleted, 0);
      overview = (await request('/overview')).value;
      assert.equal(overview.accounts.find((item) => item.id === account.id).group, defaultGroup);
      assert.equal(overview.keys.find((key) => key.id === sharedKey.id).group, defaultGroup);
      assert.equal(overview.keys.find((key) => key.id === boundKey.id).group, defaultGroup);

      // 删除分组：账号连同绑定密钥一起删除，其他分组的共享密钥不受影响
      const settled = (state) => ['failed', 'cancelled', 'complete'].includes(state);
      if (!settled((await request(`/jobs/${job.id}`)).value.state)) {
        await request(`/jobs/${job.id}/cancel`, {});
        await until(async () => settled((await request(`/jobs/${job.id}`)).value.state));
      }
      await request('/account-groups', { groups: [...groups, 'trash'], defaultGroup });
      await request('/accounts/move', { ids: [account.id], group: 'trash' });
      removal = await request('/account-groups/delete', { group: 'trash', mode: 'delete' });
      assert.equal(removal.value.deleted, 1);
      assert.equal(removal.value.revokedKeys, 1);
      assert.equal(removal.value.warnings, undefined);
      overview = (await request('/overview')).value;
      assert.equal(overview.accounts.some((item) => item.id === account.id), false);
      assert.equal(overview.keys.some((key) => key.id === boundKey.id), false);
      assert.equal(overview.keys.find((key) => key.id === sharedKey.id).group, defaultGroup);
      assert.equal(fs.existsSync(store.accountDir(account.id)), false);
      boundKey = null;
      job = null;

      // 默认分组不能删除，目标分组必须存在，处理方式必须明确
      await request('/account-groups/delete', { group: defaultGroup, mode: 'move', targetGroup: 'vip' }, { status: 400 });
      await request('/account-groups/delete', { group: 'missing', mode: 'move', targetGroup: defaultGroup }, { status: 404 });
      await request('/account-groups/delete', { group: 'missing', mode: 'bogus' }, { status: 400 });
      await request('/account-groups/delete', { group: 'missing', mode: 'move', targetGroup: 'missing' }, { status: 404 });
    } finally {
      await cleanup();
    }
  });

}
