import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { until } from '../gateway-fixture.mjs';
import { adminScripts } from '../admin-assets.mjs';
import http from 'node:http';

export async function testAccounts({ test, request, jobUntil, completed, store, mockState, jwt, base, cookie, csrf, listen, legacyStaging }) {
  let proxyHits = 0;
  const forwardProxy = http.createServer((req, res) => {
    proxyHits++;
    let target;
    try { target = new URL(req.url); } catch { res.writeHead(400).end(); return; }
    const headers = { ...req.headers };
    delete headers['proxy-authorization'];
    const upstream = http.request(target, { method: req.method, headers }, (response) => {
      res.writeHead(response.statusCode, response.headers);
      response.pipe(res);
    });
    upstream.on('error', () => { if (!res.headersSent) res.writeHead(502); res.end(); });
    req.pipe(upstream);
  });
  let account, secondAccount, key;
  await test('异常请求、未知路由和请求大小校验', async () => {
    await request('/missing', undefined, { status: 404 });
    await request('/account-login', {}, { status: 400 });
    await request('/account-login', { cookie: 'x'.repeat(66000) }, { status: 413 });
    const response = await fetch(base + '/admin/api/keys', {
      method: 'POST', headers: { cookie, 'x-capy-admin': '1', 'x-csrf-token': csrf, 'content-type': 'application/json' }, body: '{invalid',
    });
    assert.equal(response.status, 400);
  });
  let configuredProxy;
  await test('管理员可安全管理 HTTP 代理，认证信息不会出现在列表或响应中', async () => {
    const proxyBase = await listen(forwardProxy);
    const proxyURL = `http://proxy-test-user:proxy-test-secret@${new URL(proxyBase).host}`;
    const created = await request('/proxies', { name: '本地测试出口', url: proxyURL }, { status: 201 });
    configuredProxy = created.value;
    assert.equal(configuredProxy.enabled, true);
    assert.equal(configuredProxy.scheme, 'http');
    assert.ok(!JSON.stringify(configuredProxy).includes('proxy-test'));
    assert.equal(store.readState('', 'proxies').proxies[0].url, proxyURL);
    assert.equal(fs.existsSync(path.join(store.POOL_DIR, 'proxies.json')), false);
    const overview = JSON.stringify((await request('/overview')).value);
    assert.ok(overview.includes('本地测试出口'));
    assert.ok(!overview.includes('proxy-test-user'));
    assert.ok(!overview.includes('proxy-test-secret'));
    await request('/proxies', { name: '无效代理', url: 'ftp://127.0.0.1:21' }, { status: 400 });
    await request('/proxies', { name: '重复代理', url: proxyURL }, { status: 409 });
    await request(`/proxies/${configuredProxy.id}/toggle`, { enabled: false });
    assert.equal((await request('/overview')).value.proxies[0].enabled, false);
    await request(`/proxies/${configuredProxy.id}/toggle`, { enabled: true });
  });
  await test('邮箱验证码登录隔离子进程，错误验证码可重试，账号私密落盘', async () => {
    const { value: job } = await request('/account-login', { name: '邮箱账号', email: 'friend@example.com' }, { status: 202 });
    account = job.accountId;
    const prompt = await jobUntil(job.id, (value) => value.state === 'code');
    assert.equal(prompt.prompt.strategy, 'email_code');
    assert.equal(prompt.existing, false);
    assert.equal(prompt.name, '邮箱账号');
    assert.equal(prompt.email, 'friend@example.com');
    const lock = path.join(store.POOL_DIR, `account-${account}.lock`);
    assert.throws(() => store.acquireLock(lock), /其他进程/);
    await request(`/jobs/${job.id}/code`, { code: 'wrong' });
    await jobUntil(job.id, (value) => value.state === 'code' && value.prompt.attempt === 2);
    await request(`/jobs/${job.id}/code`, { code: '123456' });
    await completed(job.id);
    const release = store.acquireLock(lock);
    release();
    const directory = store.accountDir(account);
    assert.equal(store.readState(account, 'auth').email, 'friend@example.com');
    assert.equal(store.readState(account, 'device').deviceId, 'device-1');
    for (const file of ['auth.json', 'device.json']) assert.equal(fs.existsSync(path.join(directory, file)), false);
    assert.equal(store.loadPool().accounts[0].enabled, true);
    assert.ok(proxyHits > 0, 'login HTTP requests should use the configured IP proxy');
    assert.ok(!store.rawState(account, 'auth').includes('123456'));
  });
  await test('生成账号绑定密钥，统一端口可用，管理列表隐藏凭据和哈希', async () => {
    const { value } = await request('/keys', { name: '发给小王', accountId: account }, { status: 201 });
    key = value;
    assert.equal(store.readState('', 'key-vault').key.length, 64);
    assert.equal(fs.existsSync(path.join(store.POOL_DIR, 'key-vault.json')), false);
    assert.ok(!store.rawState('', 'pool').includes(key.secret));
    assert.equal(store.authenticate(store.loadPool(), key.secret).accountId, account);
    const overview = JSON.stringify((await request('/overview')).value);
    for (const secret of [key.secret, 'admin-auth-cookie', 'private-device-token', jwt, '"hash"', '"sealedSecret"']) assert.ok(!overview.includes(secret));
    assert.ok(overview.includes('发给小王'));
    await request('/overview', undefined, { status: 401, headers: { cookie: '', authorization: `Bearer ${key.secret}` } });
  });
  await test('验证码登录后无需重启：绑定密钥读取模型并通过刚注册的设备发起对话', async () => {
    const headers = { authorization: `Bearer ${key.secret}`, 'content-type': 'application/json' };
    const catalog = await fetch(base + '/v1/models', { headers });
    assert.equal(catalog.status, 200);
    const model = (await catalog.json()).data[0].id;
    await until(async () => (await request('/overview')).value.accounts.find((row) => row.id === account)?.ready);
    const res = await fetch(base + '/v1/chat/completions', {
      method: 'POST', headers, signal: AbortSignal.timeout(5000),
      body: JSON.stringify({ model, messages: [{ role: 'user', content: 'login relay test' }] }),
    });
    const response = await res.json();
    assert.equal(res.status, 200, JSON.stringify(response));
    assert.equal(response.choices[0].message.content, 'login relay ok');
    const { value: usage } = await request('/usage');
    assert.equal(usage.requests[0].accountId, account);
    assert.equal(usage.requests[0].keyId, key.id);
    assert.equal(usage.requests[0].outputTokens, 3);
    assert.equal((await request(`/accounts/${account}/heartbeat`, {})).value.healthy, true);
  });
  await test('共享密钥指向空分组时列表可读但对话失败，管理员改组后原密钥立即恢复', async () => {
    const { value: before } = await request('/overview');
    const original = before.defaultGroup;
    const target = 'a';
    const shared = (await request('/keys', {
      name: 'group-scope-test', group: original, maxConcurrency: 2, rpm: 30, models: ['fixture/free'],
    }, { status: 201 })).value;
    const route = `/keys/${shared.id}/group`;
    const change = { from: original, group: target };
    const headers = { authorization: `Bearer ${shared.secret}`, 'content-type': 'application/json' };
    const chat = () => fetch(base + '/v1/chat/completions', {
      method: 'POST', headers, signal: AbortSignal.timeout(5000),
      body: JSON.stringify({ model: 'fixture/free', messages: [{ role: 'user', content: 'login relay test group scope' }] }),
    });
    try {
      await request('/account-groups', { groups: [...before.groups, target], defaultGroup: target });
      await request('/accounts/move', { ids: [account], group: target });
      const current = (await request('/overview')).value;
      assert.equal(current.keys.find(k => k.id === shared.id).group, original);
      assert.equal(current.keys.find(k => k.id === key.id).group, target);
      assert.equal((await fetch(base + '/readyz')).status, 200);
      assert.equal((await fetch(base + '/v1/models', { headers })).status, 200);
      const legacyHeader = { authorization: `bearer  ${shared.secret}` };
      assert.equal((await fetch(base + '/v1/models', { headers: legacyHeader })).status, 200);
      const failed = await chat();
      assert.equal(failed.status, 503);
      assert.match((await failed.json()).error.message, /no available capy account/);
      await request(route, change, { status: 403, headers: { 'x-csrf-token': '' } });
      await request(route, { ...change, group: 'missing' }, { status: 400 });
      await request(`/keys/${key.id}/group`, { from: target, group: original }, { status: 409 });
      await request(route, change);
      await request(route, change, { status: 409 });
      const updated = (await request('/overview')).value.keys.find(k => k.id === shared.id);
      assert.deepEqual(updated, { ...current.keys.find(k => k.id === shared.id), group: target });
      assert.equal((await request(`/keys/${shared.id}/secret`, {})).value.secret, shared.secret);
      const success = await chat();
      assert.equal(success.status, 200);
      assert.equal((await success.json()).choices[0].message.content, 'login relay ok');
    } finally {
      await request(`/keys/${shared.id}/delete`, {});
      await request('/accounts/move', { ids: [account], group: original });
      await request('/account-groups', { groups: before.groups, defaultGroup: original });
    }
  });
  await test('绑定密钥的模型限制同步到 Capy2api，更新及清空后无需重启', async () => {
    const headers = { authorization: `Bearer ${key.secret}`, 'content-type': 'application/json' };
    const models = async () => (await (await fetch(base + '/v1/models', { headers })).json()).data;
    const model = (await models())[0].id;
    const update = allowed => request(`/keys/${key.id}/limits`, { maxConcurrency: 2, rpm: 60, models: allowed });
    await update(['not-allowed']);
    assert.deepEqual(await models(), []);
    const response = await fetch(base + '/v1/chat/completions', {
      method: 'POST', headers, body: JSON.stringify({ model, messages: [{ role: 'user', content: 'fixture' }] }),
    });
    assert.equal(response.status, 403);
    await update([]);
    assert.equal((await models())[0].id, model);
  });
  await test('复制密钥需要管理员与 CSRF；旧密钥无法找回时可删除', async () => {
    const appScript = await adminScripts(base);
    assert.doesNotMatch(appScript, /重置密钥|\/rotate/);
    const route = `/keys/${key.id}/secret`;
    await request(route, {}, { status: 401, headers: { cookie: '', authorization: `Bearer ${key.secret}` } });
    await request(route, {}, { status: 403, headers: { 'x-csrf-token': '' } });
    await request(route, {}, { status: 403, headers: { origin: 'https://example.invalid' } });
    await request(route, undefined, { status: 404 });
    assert.equal((await request(route, {})).value.secret, key.secret);
    const legacy = 'legacy-test-key';
    store.editPool((pool) => { pool.keys.push({ id: 'legacy', hash: store.hashKey(legacy), enabled: true, group: 'default', maxConcurrency: 2, rpm: 60 }); });
    assert(store.authenticate(store.loadPool(), legacy));
    assert.equal((await request('/overview')).value.keys.find((item) => item.id === 'legacy').canCopy, false);
    await request('/keys/legacy/secret', {}, { status: 409 });
    await request('/keys/legacy/rotate', {}, { status: 404 });
    await request('/keys/legacy/delete', {});
    assert.equal(store.authenticate(store.loadPool(), legacy), null);
    assert.equal((await request('/overview')).value.keys.some((item) => item.id === 'legacy'), false);
    await request('/keys/legacy/delete', {}, { status: 404 });
  });
  await test('拒绝无效限额和心跳间隔，不改动已保存的配置', async () => {
    for (const invalid of [0, -1, null, true, '2', 1.5]) {
      await request(`/keys/${key.id}/limits`, { maxConcurrency: invalid, rpm: 10 }, { status: 400 });
      await request(`/keys/${key.id}/limits`, { maxConcurrency: 1, rpm: invalid }, { status: 400 });
      await request('/settings', { heartbeatIntervalSeconds: invalid }, { status: 400 });
    }
    await request('/settings', { heartbeatIntervalSeconds: 86401 }, { status: 400 });
    const view = (await request('/overview')).value;
    assert.equal(view.settings.heartbeatIntervalSeconds, 60);
    assert.equal(view.keys.find((item) => item.id === key.id).maxConcurrency, 2);
  });
  await test('删除密钥立即撤销访问，可重新生成并停用、启用', async () => {
    const oldKey = key;
    await request(`/keys/${oldKey.id}/delete`, {});
    assert.equal(store.authenticate(store.loadPool(), oldKey.secret), null);
    assert.equal((await request('/overview')).value.keys.some((item) => item.id === oldKey.id), false);
    const { value } = await request('/keys', { name: '重新生成的访问密钥', accountId: account, maxConcurrency: oldKey.maxConcurrency, rpm: oldKey.rpm }, { status: 201 });
    key = value;
    assert.notEqual(key.id, oldKey.id);
    assert.notEqual(key.secret, oldKey.secret);
    assert.ok(store.authenticate(store.loadPool(), key.secret));
    await request(`/keys/${key.id}/toggle`, { enabled: false });
    assert.equal(store.authenticate(store.loadPool(), key.secret), null);
    await request(`/keys/${key.id}/toggle`, { enabled: true });
    await request(`/accounts/${account}/toggle`, { enabled: false });
    assert.equal(store.loadPool().accounts[0].enabled, false);
    await request(`/accounts/${account}/toggle`, { enabled: true });
  });
  await test('cookie 导入注册独立设备，支持共享号池密钥', async () => {
    const { value } = await request('/account-login', { name: '小李的账号', cookie: '__client=friend-cookie' }, { status: 202 });
    secondAccount = value.accountId;
    await completed(value.id);
    assert.notEqual(store.readState(secondAccount, 'device').deviceId, 'device-1');
    const { value: shared } = await request('/keys', { name: '共享访问', accountId: null, maxConcurrency: 1, rpm: 30 }, { status: 201 });
    const saved = store.authenticate(store.loadPool(), shared.secret);
    assert.equal(saved.accountId, null);
    assert.equal(saved.group, 'default');
    assert.equal(saved.rpm, 30);
  });
  await test('登录已有账号使用 Capy 账号密码，不依赖邮箱验证码', async () => {
    const previousEmail = mockState.sessionEmail;
    mockState.sessionEmail = 'password-login@example.com';
    mockState.passwordIdentifier = 'password-login@example.com';
    mockState.accountPassword = 'correct-account-password';
    const created = [];
    try {
      const { value: job } = await request('/account-login', { name: '密码登录账号', email: 'password-login@example.com', password: mockState.accountPassword }, { status: 202 });
      created.push(job.accountId);
      assert.equal(job.method, 'password');
      assert.ok(!job.signup);
      await completed(job.id);
      const row = store.loadPool().accounts.find((item) => item.id === job.accountId);
      assert.equal(row.enabled, true);
      assert.equal(row.email, 'password-login@example.com');
      assert.equal(store.readState(job.accountId, 'auth').email, 'password-login@example.com');
      assert.ok(!JSON.stringify(await request(`/jobs/${job.id}`)).includes(mockState.accountPassword));
      const savedCredentials = store.readState(job.accountId, 'mailbox');
      assert.ok(savedCredentials.sealed);
      assert.ok(!JSON.stringify(savedCredentials).includes(mockState.accountPassword));
      assert.ok(!store.rawState(job.accountId, 'mailbox').includes(mockState.accountPassword));
      assert.equal((await request('/overview')).value.accounts.find((item) => item.id === job.accountId).mailboxSaved, true);

      mockState.passwordIdentifier = 'password-wrong@example.com';
      mockState.accountPassword = 'right-account-password';
      const { value: rejected } = await request('/account-login', { email: 'password-wrong@example.com', password: 'wrong-account-password' }, { status: 202 });
      created.push(rejected.accountId);
      const failed = await until(async () => {
        const { value } = await request(`/jobs/${rejected.id}`);
        return value.state === 'failed' && value;
      });
      assert.match(failed.message, /账号密码不正确/);
      assert.ok(!failed.message.includes('wrong-account-password'));
    } finally {
      mockState.passwordIdentifier = undefined;
      mockState.accountPassword = undefined;
      mockState.sessionEmail = previousEmail;
      for (const id of created) {
        store.editPool((pool) => { pool.accounts = pool.accounts.filter((item) => item.id !== id); });
      }
    }
  });
  await test('重新登录使用本地保存的旧密码，不要求再次输入', async () => {
    const previousEmail = mockState.sessionEmail;
    mockState.sessionEmail = 'saved-password@example.com';
    mockState.passwordIdentifier = 'saved-password@example.com';
    mockState.accountPassword = 'saved-account-password';
    const created = [];
    try {
      const { value: job } = await request('/account-login', {
        email: 'saved-password@example.com', password: mockState.accountPassword,
      }, { status: 202 });
      created.push(job.accountId);
      await completed(job.id);
      const saved = (await request('/overview')).value.accounts.find((item) => item.id === job.accountId);
      assert.equal(saved.passwordSaved, true);
      const { value: relogin } = await request('/account-login', {
        accountId: job.accountId, useSavedPassword: true,
      }, { status: 202 });
      assert.equal(relogin.method, 'password');
      assert.equal(relogin.existing, true);
      await completed(relogin.id);
      assert.equal(store.loadPool().accounts.find((item) => item.id === job.accountId).enabled, true);
      await request('/account-login', {
        accountId: job.accountId, useSavedPassword: true, password: 'another-password',
      }, { status: 400 });
      await request('/account-login', {
        accountId: secondAccount, email: 'saved-password@example.com', useSavedPassword: true,
      }, { status: 400 });
    } finally {
      mockState.passwordIdentifier = undefined;
      mockState.accountPassword = undefined;
      mockState.sessionEmail = previousEmail;
      for (const id of created) {
        store.editPool((pool) => { pool.accounts = pool.accounts.filter((item) => item.id !== id); });
        fs.rmSync(store.accountDir(id), { recursive: true, force: true });
      }
    }
  });
  await test('登录成功后需要时自动完成 onboarding 五个步骤', async () => {
    const previousEmail = mockState.sessionEmail;
    mockState.sessionEmail = 'onboarding-login@example.com';
    mockState.passwordIdentifier = 'onboarding-login@example.com';
    mockState.accountPassword = 'onboarding-account-password';
    mockState.needsOnboarding = true;
    mockState.activeOrgId = 'org_admin';
    mockState.onboardingRequests = [];
    let created;
    try {
      const { value: job } = await request('/account-login', { name: '引导账号', email: 'onboarding-login@example.com', password: mockState.accountPassword }, { status: 202 });
      created = job.accountId;
      await completed(job.id);
      const detail = (await request(`/jobs/${job.id}`)).value;
      for (const stage of ['onboarding_workspace_for', 'onboarding_workspace_name', 'onboarding_subscription', 'onboarding_github', 'onboarding_features']) {
        assert.ok(detail.history.some((step) => step.stage === stage), `missing stage ${stage}`);
      }
      assert.deepEqual(mockState.onboardingRequests, [
        { path: '/app/organizations', body: { name: "onboarding-login's workspace" } },
        { path: '/app/me/account/name', body: { firstName: 'onboarding-login', lastName: '' } },
        { path: '/app/promotions/onboarding/complete', body: { orgId: 'org_new' } },
        { path: '/app/me/preferences', body: { preferredOrgId: 'org_new' } },
      ]);
      assert.equal(store.readState(job.accountId, 'auth').orgId, 'org_new');
      assert.equal(store.readState(job.accountId, 'device').orgId, 'org_new');
    } finally {
      mockState.needsOnboarding = false;
      mockState.activeOrgId = 'org_admin';
      mockState.onboardingRequests = [];
      mockState.passwordIdentifier = undefined;
      mockState.accountPassword = undefined;
      mockState.sessionEmail = previousEmail;
      if (created) store.editPool((pool) => { pool.accounts = pool.accounts.filter((item) => item.id !== created); });
    }
  });
  await test('重新登录失败保留原始凭据，账号保持停用以便重新处理', async () => {
    const before = store.rawState(account, 'auth');
    mockState.rejectEnroll = true;
    const { value } = await request('/account-login', { accountId: account, cookie: '__client=relogin-cookie' }, { status: 202 });
    await until(async () => (await request(`/jobs/${value.id}`)).value.state === 'failed');
    assert.equal(fs.existsSync(legacyStaging), false);
    assert.equal(store.rawState(account, 'auth'), before);
    assert.equal(store.loadPool().accounts.find((item) => item.id === account).enabled, false);
    mockState.rejectEnroll = false;
    const { value: retry } = await request('/account-login', { accountId: account, cookie: '__client=relogin-cookie' }, { status: 202 });
    await completed(retry.id);
    assert.equal(store.loadPool().accounts.find((item) => item.id === account).enabled, true);
  });
  await test('重新登录部分写入失败时回滚凭据，保留停用状态', async () => {
    const oldAuth = store.rawState(account, 'auth');
    const { value } = await request('/account-login', { accountId: account, email: 'retry@example.com' }, { status: 202 });
    await jobUntil(value.id, (job) => job.state === 'code');
    assert.equal(fs.existsSync(legacyStaging), false, 'an in-flight job must not create credential staging');
    // Reject the device update after auth has been written in the same transaction.
    store.execSQL(`CREATE TRIGGER fail_test_device BEFORE UPDATE ON state_documents
      WHEN OLD.name = 'device' BEGIN SELECT RAISE(ABORT, 'test device update failure'); END;`);
    try {
      await request(`/jobs/${value.id}/code`, { code: '123456' });
      const failed = await until(async () => {
        const { value: current } = await request(`/jobs/${value.id}`);
        return current.state === 'failed' && current;
      });
      assert.match(failed.message, /无法保存账号凭据/);
      assert.equal(store.rawState(account, 'auth'), oldAuth);
      assert.equal(store.loadPool().accounts.find((item) => item.id === account).enabled, false);
    } finally {
      store.execSQL('DROP TRIGGER fail_test_device');
    }
  });
  await test('设备身份重复时保留账号，不落盘凭据', async () => {
    // 将第二个账号的设备作为重复身份，保证当前仍在号池中。
    const device = store.readState(secondAccount, 'device');
    store.writeState(secondAccount, 'device', { ...device, deviceId: 'device-1' });
    mockState.duplicateDevice = true;
    const before = store.loadPool().accounts.length;
    let imported;
    try {
      const { value } = await request('/account-login', { name: '重复账号', cookie: '__client=duplicate' }, { status: 202 });
      imported = value.accountId;
      assert.equal(store.loadPool().accounts.length, before + 1, '登录开始前账号应先进入号池');
      assert.equal(store.loadPool().accounts.find((item) => item.id === imported).loginStatus, 'logging');
      await until(async () => (await request(`/jobs/${value.id}`)).value.state === 'failed');
      assert.equal(fs.existsSync(legacyStaging), false);
      const row = store.loadPool().accounts.find((item) => item.id === imported);
      assert.equal(store.loadPool().accounts.length, before + 1);
      assert.equal(row.enabled, false);
      assert.equal(row.loginStatus, 'failed');
      assert.match(row.loginError, /设备已经由账号/);
      assert.equal(store.readState(imported, 'auth'), null);
      assert.equal(store.readState(imported, 'device'), null);
    } finally {
      mockState.duplicateDevice = false;
      store.writeState(secondAccount, 'device', device);
      if (imported) {
        store.editPool((pool) => { pool.accounts = pool.accounts.filter((item) => item.id !== imported); });
        fs.rmSync(store.accountDir(imported), { recursive: true, force: true });
      }
    }
  });
  await test('取消邮箱登录终止子进程后释放锁，账号保留为已取消状态', async () => {
    const before = store.loadPool().accounts.length;
    let imported;
    try {
      const { value } = await request('/account-login', { name: '待取消', email: 'cancel@example.com' }, { status: 202 });
      imported = value.accountId;
      assert.equal(store.loadPool().accounts.length, before + 1);
      await jobUntil(value.id, (job) => job.state === 'code');
      await request(`/jobs/${value.id}/cancel`, {});
      assert.equal((await request(`/jobs/${value.id}`)).value.state, 'cancelled');
      assert.equal(fs.existsSync(legacyStaging), false);
      const release = store.acquireLock(path.join(store.POOL_DIR, `account-${value.accountId}.lock`));
      release();
      const row = store.loadPool().accounts.find((item) => item.id === imported);
      assert.equal(row.loginStatus, 'cancelled');
      assert.equal(row.enabled, false);
    } finally {
      if (imported) {
        store.editPool((pool) => { pool.accounts = pool.accounts.filter((item) => item.id !== imported); });
        fs.rmSync(store.accountDir(imported), { recursive: true, force: true });
      }
    }
    assert.equal(store.loadPool().accounts.length, before);
  });
  return { account, secondAccount, key };
}
