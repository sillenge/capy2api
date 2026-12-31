// 管理页回归通过本地认证服务和真实登录子进程验证，不使用真实账号。
import { spawnSync } from 'node:child_process';
import assert from 'node:assert/strict';
import { createCipheriv, scryptSync } from 'node:crypto';
import { browserSignupFixture } from './browser-signup-fixture.mjs';
import { fixture } from './pool-fixture.mjs';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import http from 'node:http';
import { WebSocketServer } from 'ws';
import { once } from 'node:events';
import { root, launchGateway, stop, stopGateways, until } from './gateway-fixture.mjs';
import { mailboxFixture, mailboxTls } from './mailbox-fixture.mjs';

import { testBrowser } from './admin/browser.mjs';
import { testAccounts } from './admin/accounts.mjs';
import { testInboxes } from './admin/inboxes.mjs';
import { testSignup } from './admin/signup.mjs';
import { testImports } from './admin/imports.mjs';
import { testBatch } from './admin/batch.mjs';
import { testAssets } from './admin/assets.mjs';

const browserTest = process.env.CAPY_TEST_ANT_SERVER ? {
  enabled: true, server: path.resolve(process.env.CAPY_TEST_ANT_SERVER),
  chrome: path.resolve(process.env.CAPY_TEST_CHROME || '/opt/google/chrome/chrome'),
} : undefined;
const temp = fs.mkdtempSync(path.join(os.tmpdir(), 'capy-admin-test-'));
process.env.CAPY_RELAY_DATA = path.join(temp, 'store');
const store = fixture(process.env.CAPY_RELAY_DATA);
const servers = new Set();
const results = [];
let gateway;
let setupToken;
let cookie = '';
let csrf = '';
let base;
const mockState = { sessionEmail: 'friend@example.com', rejectEnroll: false, duplicateDevice: false, needsOnboarding: false, activeOrgId: 'org_admin', onboardingRequests: [] };
let enrollCount = 0;
let mailbox;
const password = '  admin test password  ';

async function test(name, action) {
  await action();
  results.push(name);
  console.log(`  ✓ ${name}`);
}
async function listen(server) {
  servers.add(server);
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  return `http://127.0.0.1:${server.address().port}`;
}
async function launch(data = store.POOL_DIR) {
  const command = await launchGateway(temp, data, browserTest, `ws://127.0.0.1:${mock.address().port}/tunnel`);
  ({ base, setupToken } = command);
  return command;
}
async function request(route, data, options = {}) {
  const response = await fetch(`${base}/admin/api${route}`, {
    method: data === undefined ? 'GET' : 'POST',
    headers: { 'content-type': 'application/json', 'x-capy-admin': '1', cookie, 'x-csrf-token': csrf, ...options.headers },
    body: data === undefined ? undefined : JSON.stringify(data),
  });
  const value = await response.json();
  assert.equal(response.status, options.status || 200, JSON.stringify(value));
  return { response, value };
}
async function auth(route, data) {
  const result = await request(route, data);
  cookie = result.response.headers.get('set-cookie').split(';')[0];
  csrf = result.value.csrf;
  return result;
}
async function jobUntil(id, condition) {
  return until(async () => {
    const { value } = await request(`/jobs/${id}`);
    assert.notEqual(value.state, 'failed', value.message);
    return condition(value) && value;
  });
}
async function completed(id) {
  const job = await jobUntil(id, (job) => job.state === 'complete');
  assert.ok(!('credentials' in job), 'the private worker result must not be exposed in the job API');
}
const jwt = `x.${Buffer.from(JSON.stringify({ exp: Math.floor(Date.now() / 1000) + 3600, sub: 'admin_mock_user' })).toString('base64url')}.x`;
const mock = http.createServer(async (req, res) => {
  let raw = '';
  for await (const chunk of req) raw += chunk;
  const form = Object.fromEntries(new URLSearchParams(raw));
  const pathname = new URL(req.url, 'http://localhost').pathname;
  res.setHeader('content-type', 'application/json');
  const reply = (value) => res.end(JSON.stringify(value));
  const signIn = (status, extra = {}) => ({ response: { id: 'admin_signin', status, ...extra } });
  if (pathname.startsWith('/v1/client/sign_ups')) {
    assert.ok(mockState.signupFixture, 'unexpected registration request');
    mockState.signupFixture.requests.push([req.method, pathname]);
    const fields = mockState.signupFixture.fields || [];
    const pending = (unverified_fields) => ({ response: { id: 'admin_signup', status: 'missing_requirements', unverified_fields, missing_fields: fields } });
    const done = () => ({ response: { id: 'admin_signup', status: 'complete', created_session_id: 'sess_admin' } });
    if (pathname === '/v1/client/sign_ups') {
      assert.equal(req.method, 'POST');
      assert.deepEqual(form, { email_address: mockState.signupFixture.email, password: mockState.signupFixture.password });
      if (mockState.signupFixture.captcha) {
        res.statusCode = 422;
        return reply({ errors: [{ code: 'captcha_missing', message: mockState.signupFixture.password }] });
      }
      return reply(pending(['email_address']));
    }
    if (pathname.endsWith('/prepare_verification')) {
      assert.equal(req.method, 'POST');
      assert.deepEqual(form, { strategy: 'email_code' });
      mockState.deliverCode?.();
      return reply(pending(['email_address']));
    }
    if (pathname.endsWith('/attempt_verification')) {
      assert.equal(req.method, 'POST');
      assert.equal(form.strategy, 'email_code');
      if (form.code !== '123456') {
        res.statusCode = 422;
        return reply({ errors: [{ code: 'form_code_incorrect', message: form.code }] });
      }
      mockState.signupFixture.verified = true;
      return reply(fields.length ? pending([]) : done());
    }
    assert.equal(pathname, '/v1/client/sign_ups/admin_signup');
    assert.equal(req.method, 'PATCH');
    assert.equal(mockState.signupFixture.verified, true);
    assert.deepEqual(form, { first_name: '小明', last_name: '李' });
    return reply(done());
  }
  if (pathname === '/v1/client/sign_ins') {
    if (mockState.passwordIdentifier && form.identifier === mockState.passwordIdentifier) {
      return reply(signIn('needs_first_factor', { supported_first_factors: [{ strategy: 'password' }] }));
    }
    return reply(signIn('needs_first_factor', {
      supported_first_factors: [{ strategy: 'email_code', email_address_id: 'email_admin' }],
    }));
  }
  if (pathname.endsWith('/prepare_first_factor')) {
    mockState.deliverCode?.();
    return reply(signIn('needs_first_factor'));
  }
  if (pathname.endsWith('/attempt_first_factor')) {
    if (form.strategy === 'password') {
      if (form.password !== mockState.accountPassword) {
        res.statusCode = 422;
        return reply({ errors: [{ code: 'form_password_incorrect', message: 'Incorrect password' }] });
      }
      res.setHeader('set-cookie', '__client=admin-auth-cookie; Path=/; HttpOnly');
      return reply(signIn('complete', { created_session_id: 'sess_admin' }));
    }
    if (form.code !== '123456') {
      res.statusCode = 422;
      return reply({ errors: [{ code: 'form_code_incorrect', message: 'Incorrect verification code' }] });
    }
    res.setHeader('set-cookie', '__client=admin-auth-cookie; Path=/; HttpOnly');
    return reply(signIn('complete', { created_session_id: 'sess_admin' }));
  }
  if (pathname === '/v1/client') {
    res.setHeader('set-cookie', '__client=admin-auth-cookie; Path=/; HttpOnly');
    return reply({ response: { sessions: [{ id: 'sess_admin', status: 'active', user: { email_addresses: [{ email_address: mockState.sessionEmail }] } }] } });
  }
  if (pathname.endsWith('/tokens')) return reply({ jwt });
  if (pathname === '/app/models') return reply([{id: 'fixture/free', auth: 'capy', pricing: {input: 0, output: 0}}]);
  if (pathname === '/app/orgs/org_admin/models/routing') return reply({credentials: []});
  if (pathname === '/app/me') {
    return reply(mockState.needsOnboarding
      ? { orgId: null, onboardedAt: null }
      : { orgId: mockState.activeOrgId, onboardedAt: '2024-01-01T00:00:00.000Z' });
  }
  if (pathname === '/app/organizations' && req.method === 'GET') {
    return reply(mockState.needsOnboarding ? [] : [{ id: mockState.activeOrgId }]);
  }
  if (pathname === '/app/organizations' && req.method === 'POST') {
    const body = JSON.parse(raw);
    mockState.onboardingRequests.push({ path: pathname, body });
    mockState.activeOrgId = 'org_new';
    return reply({ id: 'org_new', name: body.name });
  }
  if (pathname === '/app/me/account/name' && req.method === 'PATCH') {
    const body = JSON.parse(raw);
    mockState.onboardingRequests.push({ path: pathname, body });
    return reply({ firstName: body.firstName, lastName: body.lastName, primaryEmail: mockState.sessionEmail });
  }
  if (pathname === '/app/promotions/onboarding/complete' && req.method === 'POST') {
    const body = JSON.parse(raw);
    mockState.onboardingRequests.push({ path: pathname, body });
    return reply({ orgId: body.orgId });
  }
  if (pathname === '/app/me/preferences' && req.method === 'PATCH') {
    const body = JSON.parse(raw);
    mockState.onboardingRequests.push({ path: pathname, body });
    return reply({ preferredOrgId: body.preferredOrgId });
  }
  if (pathname === '/app/orgs/org_admin/jams' && req.method === 'POST') {
    assert.equal(req.headers.authorization, `Bearer ${jwt}`);
    const body = JSON.parse(raw);
    assert.equal(body.device.deviceId, 'device-1');
    assert.match(body.message, /login relay test/);
    mockState.jam = body;
    return reply({ id: body.jamId });
  }
  if (mockState.jam) {
    const path = `/app/orgs/org_admin/jams/${mockState.jam.jamId}`;
    if (pathname === path) return reply({ status: 'idle', servedModel: mockState.jam.model });
    if (pathname === `${path}/events`) return reply({ items: [{ id: 'event-1', kind: 'assistant',
      payload: { actor: {type:'agent'}, usage: {inputTokens: 8, outputTokens: 3}, blocks: [{ type: 'tool_use', toolName: 'message_user', args: {state: 'final', text:'login relay ok'} }] } }] });
    if (pathname === '/app/orgs/org_admin/jams/archive') return reply({});
  }
  if (pathname === '/app/devices/enroll') {
    if (mockState.rejectEnroll) { res.statusCode = 403; return reply({ message: 'Enrollment blocked' }); }
    const body = JSON.parse(raw);
    assert.equal(body.os, 'linux');
    enrollCount++;
    return reply([{ orgId: mockState.activeOrgId, device: { id: `device-${mockState.duplicateDevice ? 1 : enrollCount}` }, token: 'private-device-token' }]);
  }
  res.statusCode = 404;
  reply({ message: 'Unexpected mock request' });
});

const tunnel = new WebSocketServer({ server: mock, path: '/tunnel' });
tunnel.on('connection', (socket, req) => {
  assert.equal(req.headers.authorization, 'Bearer private-device-token');
  socket.on('message', (bytes) => {
    const frame = JSON.parse(bytes.toString());
    if (frame.type === 'hello') socket.send(JSON.stringify({ type: 'session-config' }));
    if (frame.type === 'ping') socket.send(JSON.stringify({ type: 'pong' }));
  });
});

try {
  const browserSignup = browserTest && await browserSignupFixture(root, temp, listen);
  mailbox = await mailboxFixture();
  const caFile = path.join(temp, 'mailbox-ca.pem');
  fs.writeFileSync(caFile, mailboxTls.cert);
  process.env.NODE_EXTRA_CA_CERTS = caFile;
  process.env.SSL_CERT_FILE = caFile;
  const upstream = await listen(mock);
  process.env.CAPY_CLERK_BASE = upstream;
  process.env.CAPY_APP_BASE = `${upstream}/app`;
  const legacyStaging = path.join(store.POOL_DIR, 'login-pending');
  store.privateJson(path.join(legacyStaging, 'stale', 'auth.json'), { legacy: true });
  gateway = await launch();
  assert.equal(fs.existsSync(legacyStaging), false, 'startup should remove abandoned legacy staging');

  await test('空号池初始化，管理 API 未登录时只提供会话状态', async () => {
    assert.equal(store.loadPool().accounts.length, 0);
    assert.deepEqual((await request('/session')).value, { setup: true, authenticated: false });
    await request('/overview', undefined, { status: 401 });
    await request('/setup', { password, token: 'incorrect' }, { status: 403 });
    await request('/setup', { password: 'short', token: setupToken }, { status: 400 });
  });
  await test('初始化凭证保护管理员设置，密码哈希和会话 Cookie', async () => {
    const result = await auth('/setup', { password, token: setupToken, remember: true });
    const saved = store.rawState('', 'admin');
    assert.ok(!saved.includes(password));
    assert.equal(JSON.parse(saved).hash.length, 128);
    assert.equal(fs.statSync(store.DB_FILE).mode & 0o777, 0o600);
    for (const attr of ['HttpOnly', 'SameSite=Strict', 'Path=/admin', 'Max-Age=604800']) assert.ok(result.response.headers.get('set-cookie').split('; ').includes(attr));
    assert.ok(csrf);
    await request('/setup', { password, token: setupToken }, { status: 409 });
    await request('/login', { password: password.trim() }, { status: 401 });
    const initial = cookie;
    const normal = await auth('/login', { password });
    assert.match(normal.response.headers.get('set-cookie'), /Max-Age=43200/);
    await request('/overview', undefined, { status: 401, headers: { cookie: initial } });
    assert.deepEqual(store.readState('', 'admin-sessions'), {});
  });
  await test('记住管理员 7 天，重启后自动恢复，退出后永久撤销当前会话', async () => {
    const result = await auth('/login', { password, remember: true });
    assert.match(result.response.headers.get('set-cookie'), /Max-Age=604800/);
    const saved = store.rawState('', 'admin-sessions');
    assert.ok(!saved.includes(cookie.split('=')[1]) && !saved.includes(password));
    await stop(gateway);
    gateway = await launch();
    const session = await request('/session');
    assert.deepEqual(session.value, { setup: false, authenticated: true, csrf });
    assert.equal(session.response.headers.get('set-cookie'), null);
    await request('/overview');
    await request('/logout', {}, { status: 403, headers: { 'x-csrf-token': '' } });
    const logout = await request('/logout', {});
    assert.match(logout.response.headers.get('set-cookie'), /Max-Age=0/);
    await stop(gateway);
    gateway = await launch();
    assert.deepEqual((await request('/session')).value, { setup: false, authenticated: false });
    await auth('/login', { password });
  });
  await test('管理写操作要求管理员会话、CSRF 和同源请求', async () => {
    await request('/account-login', {}, { status: 403, headers: { 'x-csrf-token': '' } });
    await request('/account-login', {}, { status: 403, headers: { 'x-capy-admin': '' } });
    await request('/account-login', {}, { status: 403, headers: { origin: 'http://malicious.invalid' } });
    await request('/account-login', {}, { status: 403, headers: { 'sec-fetch-site': 'cross-site' } });
    await request('/overview', undefined, { status: 401, headers: { cookie: '', authorization: 'Bearer sk-capy-client' } });
    const response = await fetch(base + '/admin/api/overview', { headers: { origin: 'http://malicious.invalid', cookie } });
    assert.equal(response.headers.get('access-control-allow-origin'), null);
  });
  await test('统一面板使用原有会话和 CSRF，原生 API 仍需独立鉴权', async () => {
    const redirect = await fetch(base + '/panel/', { redirect: 'manual' });
    assert.equal(redirect.status, 302);
    assert.equal(redirect.headers.get('location'), '/admin');
    assert.equal((await fetch(base + '/panel/api/keys', { headers: { cookie } })).status, 401);
    await request('/gateway/config', undefined, { status: 401, headers: { cookie: '' } });
    await request('/gateway/config', {}, { status: 403, headers: { 'x-csrf-token': '' } });
    await request('/gateway/config', {}, { status: 403, headers: { origin: 'https://example.invalid' } });
    for (const route of ['overview?view=home', 'request_metrics', 'request_logs', 'logs', 'usage']) {
      await request('/gateway/' + route);
    }
  });
  await test('统一面板管理直连密钥，模型范围生效、旧版本写入被拒绝、编辑不回传明文', async () => {
    const { value: cfg } = await request('/gateway/config');
    assert.equal(cfg.writable, true);
    await request('/gateway/config', { models: { allow: ['fixture', 'other'] } });
    const { value: before } = await request('/gateway/keys');
    assert.deepEqual(before.keys, []);
    const key = 'sk-fixture-direct-example-only';
    const headers = { authorization: `Bearer ${key}` };
    const spec = { name: 'fixture', models: ['fixture'], rpm: 50 };
    await request('/gateway/keys', { revision: before.revision, keys: [{ ...spec, key }] });
    const { value: { native } } = await request('/overview');
    assert.equal(native.keys[0].name, spec.name);
    assert.ok(!JSON.stringify(native).includes(key));
    assert.notEqual(native.revision, before.revision);
    await request('/gateway/keys', {}, { status: 400 });
    await request('/gateway/keys', { revision: before.revision, keys: [] }, { status: 409 });
    const catalog = () => fetch(base + '/v1/models', { headers });
    assert.deepEqual((await (await catalog()).json()).data.map(m => m.id), ['fixture']);
    for (const disabled of [true, false]) {
      const { value: { revision } } = await request('/gateway/keys');
      await request('/gateway/keys', { revision, keys: [{ ...spec, disabled }] });
      assert.equal((await catalog()).status, disabled ? 401 : 200);
    }
    const { value: { revision } } = await request('/gateway/keys');
    await request('/gateway/keys', { revision, keys: [] });
    assert.equal((await catalog()).status, 401);
    await request('/gateway/config', { models: { ...cfg.models, allow: cfg.models.allow || [] } });
  });
  await test('直连账号与分组账号共用管理入口，启停、脱敏和删除即时生效', async () => {
    const uid = 'user_direct';
    const file = path.join(store.POOL_DIR, 'gateway', 'auths', `capy-${uid}.json`);
    const session = 'sess_fixture_direct_example_only';
    store.privateJson(file, { uid, email: 'direct@example.test', session_id: session, enabled: false });
    for (const enabled of [true, false]) {
      await request(`/gateway/accounts/${uid}/${enabled ? 'enable' : 'disable'}`, {});
      const { value } = await request('/overview');
      assert.equal(value.native.accounts[0].enabled, enabled);
      assert.equal(value.accounts.length, 0);
      assert.ok(!JSON.stringify(value).includes(session));
      await request('/account-login', { email: 'DIRECT@example.test' }, { status: 409 });
    }
    await request(`/gateway/accounts/${uid}/remove`, {});
    assert.deepEqual((await request('/overview')).value.native.accounts, []);
    assert.equal(fs.existsSync(file), false);
  });
  await test('开发者模式默认关闭，保存后开启测试接口，旧版心跳设置不会覆盖开关', async () => {
    const email = 'demo@example.test';
    const initial = (await request('/overview')).value.settings;
    assert.equal(initial.developerMode, false);
    await request('/browser-test', { target: 'preview' }, { status: 409 });
    for (const mode of ['connect', 'wait']) await request('/mailbox-test', { email, mode }, { status: 409 });
    // Mail management still reaches normal form validation without developer mode.
    await request('/mailbox-test', { email: 'invalid', mode: 'index' }, { status: 400 });
    await request('/mailbox-test', { email, mode: 'index' }, { status: 409 });
    await request('/settings', { ...initial, developerMode: 'true' }, { status: 400 });
    const saved = await request('/settings', { ...initial, developerMode: true });
    assert.equal(saved.value.developerMode, true);
    await request('/settings', { heartbeatIntervalSeconds: 60 });
    assert.equal((await request('/overview')).value.settings.developerMode, true);
  });
  await testBrowser({ test, request, jobUntil, store, gateway, browserTest, browserSignup, base, cookie, csrf, mailbox, password, mockState,
    resetEnrollCount: () => { enrollCount = 0; } });
  const { account, secondAccount, key } = await testAccounts({ test, request, jobUntil, completed, store, mockState, jwt, base, cookie, csrf, listen, legacyStaging });
  await testInboxes({ test, request, store, base, cookie, csrf });
  await testSignup({ test, request, jobUntil, completed, store, mockState, mailbox, jwt, base, cookie });
  await testImports({ test, request, jobUntil, completed, store, mockState });
  await test('退出撤销会话，密码登录保留首尾空格，连续失败限流', async () => {
    await request('/logout', {});
    await request('/overview', undefined, { status: 401 });
    await auth('/login', { password });
    for (let index = 0; index < 10; index++) await request('/login', { password: 'wrong password' }, { status: 401 });
    await request('/login', { password }, { status: 429 });
  });
  await test('管理服务关闭时等待登录子进程清理，重启保留管理员并废止旧会话', async () => {
    const { value } = await request('/account-login', { name: '关闭时清理', email: 'shutdown@example.com' }, { status: 202 });
    await jobUntil(value.id, (job) => job.state === 'code');
    await stop(gateway);
    assert.equal(fs.existsSync(legacyStaging), false);
    gateway = await launch();
    assert.equal(setupToken, undefined);
    await request('/overview', undefined, { status: 401 });
    await auth('/login', { password });
    const overview = (await request('/overview')).value;
    assert.equal(overview.settings.developerMode, true);
    await request('/settings', { ...overview.settings, developerMode: false });
    assert.equal((await request('/overview')).value.settings.developerMode, false);
    await request('/mailbox-test', { email: 'demo@example.test', mode: 'wait' }, { status: 409 });
    assert.equal(overview.accounts.length, 3);
    assert.equal(overview.accounts.find((item) => item.email === 'shutdown@example.com').loginStatus, 'cancelled');
  });
  await testBatch({ test, request, jobUntil, completed, store, base, account, secondAccount, key });
  await testAssets({ test, base });
  await test('离线密码重置需要独占锁，撤销记住的会话并保留账号与密钥', async () => {
    const next = '  test new password  ';
    const reset = input => spawnSync(path.join(root, 'start.sh'), ['--reset-admin-password', '--data', store.POOL_DIR], { input, encoding: 'utf8', timeout: 5000 });
    await auth('/login', { password, remember: true });
    const before = store.rawState('', 'pool');
    assert.equal(reset(next).status, 1, '运行中不得重置');
    await stop(gateway);
    assert.equal(reset('short').status, 1);
    const result = reset(next);
    assert.equal(result.status, 0, result.stderr);
    assert.ok(!(result.stdout + result.stderr).includes(next.trim()));
    assert.equal(store.rawState('', 'pool'), before);
    gateway = await launch();
    await request('/overview', undefined, { status: 401 });
    await request('/login', { password }, { status: 401 });
    await auth('/login', { password: next });
    assert.equal((await request('/overview')).value.capy2api, true);
  });
  await test('旧 Node 管理密码与加密密钥跨版本兼容，Go 写入保留额外字段', async () => {
    await stop(gateway);
    const data = path.join(temp, 'legacy');
    const old = fixture(data);
    const salt = '0123456789abcdef0123456789abcdef';
    old.privateJson(path.join(data, 'admin.json'), { salt, hash: scryptSync(password, salt, 64).toString('hex') });
    const vault = Buffer.alloc(32, 0x53);
    old.privateJson(path.join(data, 'key-vault.json'), { version: 1, key: vault.toString('hex') });
    const secret = 'sk-capy-legacy-encrypted-key';
    const hash = old.hashKey(secret);
    const iv = Buffer.alloc(12, 0x21);
    const cipher = createCipheriv('aes-256-gcm', vault, iv);
    cipher.setAAD(Buffer.from(`node-key:${hash}`));
    const ciphertext = Buffer.concat([cipher.update(secret), cipher.final()]);
    old.privateJson(old.POOL_FILE, { version: 1, accounts: [], extra: { value: 1 }, keys: [
      { id: 'node-key', name: 'Node 密钥', accountId: null, enabled: true, group: 'default', maxConcurrency: 2, rpm: 30, hash, extra: 'preserve', sealedSecret: Buffer.concat([iv, cipher.getAuthTag(), ciphertext]).toString('base64url') },
    ] });
    gateway = await launch(data);
    assert.equal(setupToken, undefined);
    await request('/overview', undefined, { status: 401 });
    await auth('/login', { password });
    assert.equal((await fetch(base + '/v1/models', { headers: { authorization: `Bearer ${secret}` } })).status, 200);
    assert.equal((await request('/keys/node-key/secret', {})).value.secret, secret);
    await request('/settings', { heartbeatIntervalSeconds: 123 });
    assert.deepEqual(old.loadPool().extra, { value: 1 });
    assert.equal(old.loadPool().keys[0].extra, 'preserve');
    await request('/keys/node-key/rotate', {}, { status: 404 });
    await request('/keys/node-key/delete', {});
    assert.equal(store.authenticate(old.loadPool(), secret), null);
    assert.equal(old.loadPool().keys.length, 0);
    assert.equal((await fetch(base + '/v1/models', { headers: { authorization: `Bearer ${secret}` } })).status, 401);
    await stop(gateway);
    gateway = await launch(data);
    await auth('/login', { password });
    assert.equal((await request('/overview')).value.settings.heartbeatIntervalSeconds, 123);
    assert.equal((await request('/overview')).value.keys.length, 0);
    await request('/keys/node-key/secret', {}, { status: 404 });
    await stop(gateway);
  });
  console.log(`\n${results.length} 项管理页测试全部通过。`);
} finally {
  await mailbox?.close();
  await stopGateways();
  tunnel.close();
  for (const server of servers) {
    server.closeAllConnections();
    await new Promise((resolve) => server.close(resolve));
  }
  fs.rmSync(temp, { recursive: true, force: true });
}
