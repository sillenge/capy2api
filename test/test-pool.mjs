// 号池回归使用本地 HTTP / 转发代理 / Unix socket / WebSocket，无真实账号请求。
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fixture } from './pool-fixture.mjs';
import { root, startGateway, stop, stopGateways, until as waitFor } from './gateway-fixture.mjs';
import { poolUpstreams } from './pool-upstreams.mjs';

const until = (action, timeout = 12000) => waitFor(action, timeout);
const temp = fs.mkdtempSync(path.join(os.tmpdir(), 'capy-pool-test-'));
const store = fixture(path.join(temp, 'runtime-data'));
const results = [];
const servers = [];
const agents = [];

async function test(name, action) {
  await action();
  results.push(name);
  console.log(`  ✓ ${name}`);
}

function runtimeChildren(pid) {
  return fs.readdirSync(`/proc/${pid}/task`).flatMap((tid) => {
    try { return fs.readFileSync(`/proc/${pid}/task/${tid}/children`, 'utf8').trim().split(/\s+/).filter(Boolean).map(Number); }
    catch (error) { if (error.code === 'ENOENT') return []; throw error; }
  });
}

try {
  // 通过真实启动器、真实 server 和 worker 验证进程隔离与 Unix socket 通信。
  const project = path.join(temp, 'runtime project');
  const runtimeData = path.join(temp, 'runtime-data');
  fs.mkdirSync(project);
  for (const name of ['start.sh', 'models.json', 'admin']) {
    fs.cpSync(path.join(root, name), path.join(project, name), { recursive: true });
  }
  fs.writeFileSync(path.join(project, 'config.json'), JSON.stringify({
    port: 0, host: '127.0.0.1', execMode: 'local', localKey: 'legacy-key',
    defaultModel: 'fixture/default', realtime: false, archive: false,
  }));
  const { ws, hellos, observedRequests, heartbeatStatus, heartbeatCount, jams, upstreamBase, proxyBase, proxyObservations } = await poolUpstreams(agents, servers);
  const env = { ...process.env, CAPY_CLERK_BASE: upstreamBase, CAPY_APP_BASE: `${upstreamBase}/app`, CAPY_RELAY_DATA: runtimeData, CAPY_CONFIG_FILE: path.join(project, 'config.json'),
    CAPY_TUNNEL_URL: `ws://127.0.0.1:${ws.address().port}`, CAPY_PROXY_BIN: process.env.CAPY_PROXY_BIN || path.join(root, 'bin', 'capy-proxy') };
  const launch = () => startGateway(project, env);
  const runtimeFile = path.join(runtimeData, 'pool.json');
  const statusFile = path.join(runtimeData, 'pool-status.json');
  const update = store.editPool;
  function fixture(id, legacy = false) {
    const auth = { jar: { __client: 'test' }, sessionId: `sess_${id}`, email: `${id}@example.test`, orgId: `org_${id}` };
    const device = { token: `token_${id}`, deviceId: `device_${id}`, orgId: `org_${id}` };
    if (legacy) {
      store.privateJson(path.join(store.accountDir(id), 'auth.json'), auth);
      store.privateJson(path.join(store.accountDir(id), 'device.json'), device);
    } else {
      store.writeState(id, 'auth', auth);
      store.writeState(id, 'device', device);
    }
  }
  const account = (id) => ({ id, enabled: true, groups: ['default'], maxConcurrency: 2, priority: 0, revision: 1 });
  for (const id of ['main', 'second']) fixture(id, true);
  store.privateJson(runtimeFile, { version: 1, accounts: [account('main'), account('second')], keys: [] });
  let runtime;
  let runtimeKey, runtimeKeyId, cookie, csrf;
  let runtimeBase;
  async function admin(route, input, status = 200) {
    const response = await fetch(`${runtimeBase}/admin/api${route}`, {
      method: input === undefined ? 'GET' : 'POST',
      headers: { 'content-type': 'application/json', 'x-capy-admin': '1', cookie: cookie || '', 'x-csrf-token': csrf || '' },
      body: input === undefined ? undefined : JSON.stringify(input),
    });
    const body = await response.json();
    assert.equal(response.status, status, JSON.stringify(body));
    return { response, body };
  }
  function requestChat(fields = {}) {
    return fetch(runtimeBase + '/v1/chat/completions', {
      method: 'POST',
      headers: { authorization: `Bearer ${runtimeKey}`, 'content-type': 'application/json' },
      body: JSON.stringify({ messages: [{ role: 'user', content: 'hello' }], ...fields }),
      signal: AbortSignal.timeout(6000),
    });
  }
  await test('真实入口单端口启动两个隔离账号和设备连接，网页发放密钥', async () => {
    runtime = launch();
    await until(() => {
      assert.equal(runtime.exitCode, null, runtime.output);
      return store.readJson(statusFile)?.accounts.filter((account) => account.ready).length === 2;
    });
    const status = store.readJson(statusFile);
    runtimeBase = `http://127.0.0.1:${status.port}`;
    assert.equal(status.pid, runtime.pid);
    const setup = await admin('/setup', { password: 'test-only-admin-pass', token: runtime.output.match(/#setup=(\S+)/)?.[1] });
    cookie = setup.response.headers.get('set-cookie').split(';')[0];
    csrf = setup.body.csrf;
    const issued = await admin('/keys', { name: 'runtime-key', maxConcurrency: 20, rpm: 1000 }, 201);
    runtimeKey = issued.body.secret;
    runtimeKeyId = issued.body.id;
    assert(!JSON.stringify((await admin('/overview')).body).includes(runtimeKey));
    assert(hellos.has('device_main'));
    assert(hellos.has('device_second'));
    const response = await fetch(runtimeBase + '/v1/models', { headers: { authorization: `Bearer ${runtimeKey}` } });
    assert.equal(response.status, 200);
    assert(Array.isArray((await response.json()).data));
    for (const id of ['main', 'second']) {
      const config = store.runtimeConfig(id);
      assert.notEqual(config.localKey, 'legacy-key');
      assert.equal(config.timeoutMs, 180000);
      assert.equal(config.archive, false);
      assert.equal(config.strictModel, true);
      assert.equal(config.defaultModel, undefined);
      assert.equal(config.capabilityHint, undefined);
      assert.equal(config.execMode, undefined);
      assert.equal(config.realtime, undefined);
    }
  });
  await test('Go 提供模型目录，默认模型与别名透传到实际账号适配器', async () => {
    const catalog = await fetch(runtimeBase + '/models', { headers: { authorization: `Bearer ${runtimeKey}` } });
    assert.equal(catalog.status, 200);
    const advertised = (await catalog.json()).data.filter((model) => model.id === 'deepseek/deepseek-v4.1-flash-ads');
    assert.equal(advertised.length, 1);
    assert.equal(advertised[0].capy.free, true);

    const reply = await requestChat();
    assert.equal(reply.status, 200);
    const json = await reply.json();
    assert.equal(json.model, 'fixture/default');
    assert.equal(json.choices[0].message.content, 'mock reply');
    assert.equal([...jams.values()].at(-1).modelId, 'fixture/default');

    const stream = await requestChat({ model: 'deepseek-v4.1-flash-1017', stream: true });
    assert.equal(stream.status, 200);
    assert.match(stream.headers.get('content-type'), /text\/event-stream/);
    const lines = (await stream.text()).split('\n').filter((line) => line.startsWith('data: ')).map((line) => line.slice(6));
    assert.equal(lines.pop(), '[DONE]');
    const frames = lines.map((line) => JSON.parse(line));
    assert(frames.every((frame) => frame.model === advertised[0].id));
    assert.equal(frames[0].choices[0].delta.role, 'assistant');
    assert.equal(frames.map((frame) => frame.choices[0]?.delta?.content || '').join(''), 'mock reply');
    assert.equal([...jams.values()].at(-1).modelId, advertised[0].id);
  });
  await test('Go 生成对话提示词、标题和错误，并覆盖客户端伪造字段', async () => {
    const before = jams.size;
    const response = await requestChat({
      messages: [{ role: 'system', content: 'be exact' }, { role: 'user', content: 'question' }],
      __capyGoPrompt: { prompt: 'forged prompt', title: 'forged title' },
    });
    assert.equal(response.status, 200);
    await response.arrayBuffer();
    assert.equal(jams.size, before + 1);
    const jam = [...jams.values()].at(-1);
    assert.match(jam.message, /^以下是系统指示，请在整段对话中始终遵守：\nbe exact\n\n补充事实：/);
    assert.match(jam.message, /【用户】question\n【助手】$/);
    assert.notEqual(jam.message, 'forged prompt');
    assert.notEqual(jam.title, 'forged title');

    const invalid = await requestChat({ messages: [] });
    assert.equal(invalid.status, 400);
    assert.equal((await invalid.json()).error.message, 'messages 不能为空');
    assert.equal(jams.size, before + 1);
  });
  await test('现有密钥可再次复制，修改 RPM 不换密钥且立即生效', async () => {
    const { body: issued } = await admin('/keys', { name: 'adjustable' }, 201);
    const reveal = await admin(`/keys/${issued.id}/secret`, {});
    assert.equal(reveal.body.secret, issued.secret);
    assert.equal(reveal.response.headers.get('cache-control'), 'no-store');
    const headers = { authorization: `Bearer ${issued.secret}` };
    assert.equal((await fetch(runtimeBase + '/v1/models', { headers })).status, 200);
    await admin(`/keys/${issued.id}/limits`, { maxConcurrency: 3, rpm: 1 });
    assert.equal((await fetch(runtimeBase + '/v1/models', { headers })).status, 429);
    await admin(`/keys/${issued.id}/limits`, { maxConcurrency: 3, rpm: 2 });
    assert.equal((await fetch(runtimeBase + '/v1/models', { headers })).status, 200);
    assert.equal((await admin(`/keys/${issued.id}/secret`, {})).body.secret, issued.secret);
  });
  await test('设置心跳间隔后自动摘除和恢复账号，不改动账号配置和设备连接', async () => {
    const accountStatus = () => store.readJson(statusFile)?.accounts.find((item) => item.id === 'main');
    assert.equal((await admin('/overview')).body.settings.heartbeatIntervalSeconds, 60);
    const { body: bound } = await admin('/keys', { name: 'bound heartbeat', accountId: 'main' }, 201);
    const request = (secret, route = '/v1/models') => fetch(runtimeBase + route, { headers: { authorization: `Bearer ${secret}` } });
    assert.equal((await request(bound.secret, '/internal/heartbeat')).status, 404);
    const firstModelResponse = await request(bound.secret);
    assert.equal(firstModelResponse.status, 200, await firstModelResponse.text());
    const initialCount = heartbeatCount.get('main');
    const socket = hellos.get('device_main');
    heartbeatStatus.set('main', 403);
    await admin('/settings', { heartbeatIntervalSeconds: 1 });
    await until(() => accountStatus()?.heartbeat === 'unhealthy');
    assert(heartbeatCount.get('main') > initialCount);
    assert.equal(accountStatus().running, true);
    assert.equal(accountStatus().ready, false);
    assert.equal((await request(bound.secret)).status, 429);
    await until(() => { const second = store.readJson(statusFile)?.accounts.find((item) => item.id === 'second'); return second?.ready && (!second.cooldownUntil || Date.parse(second.cooldownUntil) <= Date.now()); }, 12000);
    assert.equal((await request(runtimeKey)).status, 200);
    const view = (await admin('/overview')).body.accounts.find((item) => item.id === 'main');
    assert.equal(view.heartbeat, 'unhealthy');
    assert(Number.isFinite(Date.parse(view.heartbeatCheckedAt)));
    assert.match(view.error, /403/);
    assert.deepEqual(store.loadPool().accounts.find((item) => item.id === 'main'), account('main'));
    heartbeatStatus.delete('main');
    await until(() => accountStatus()?.heartbeat === 'healthy');
    const restoredModelResponse = await request(bound.secret);
    assert.equal(restoredModelResponse.status, 200, await restoredModelResponse.text());
    assert.equal(hellos.get('device_main'), socket);
    await admin('/settings', { heartbeatIntervalSeconds: 60 });
  });
  await test('无法匹配的工具调用不会回落到本机执行', async () => {
    const socket = hellos.get('device_main');
    const streamId = 2;
    const marker = path.join(temp, 'unexpected-local-file');
    const invocation = Buffer.from(JSON.stringify({ handler: 'file_write', invocationId: 'unmatched',
      params: { path: marker, content: 'should not be written' } }));
    const frame = Buffer.alloc(4 + invocation.length);
    frame.writeUInt32BE(streamId);
    invocation.copy(frame, 4);
    const chunks = [];
    let closed = false;
    function onMessage(bytes, binary) {
      if (binary) {
        if (bytes.readUInt32BE(0) === streamId) chunks.push(bytes.subarray(4));
      } else {
        const event = JSON.parse(bytes.toString());
        if (event.type === 'close' && event.streamId === streamId) closed = true;
      }
    }
    socket.on('message', onMessage);
    try {
      socket.send(JSON.stringify({ type: 'open', streamId, kind: 'invoke', method: 'POST', path: '/v1/invocations?wait=5000', headers: {} }));
      socket.send(frame, { binary: true });
      socket.send(JSON.stringify({ type: 'close', streamId }));
      await until(() => closed);
      const result = JSON.parse(Buffer.concat(chunks));
      assert.equal(result.result?.kind, 'failure');
      assert.match(result.result?.message, /服务器不执行/);
      assert.equal(fs.existsSync(marker), false);
    } finally { socket.off('message', onMessage); }
  });
  await test('运行中的号池禁止重复启动', async () => {
    const duplicate = launch();
    assert.equal(await duplicate.closed, 1);
    assert(duplicate.output.includes('其他进程'));
    assert(store.alive(store.readJson(statusFile).pid));
  });
  await test('账号登录锁阻止网页同时修改该账号', async () => {
    const before = store.rawState('', 'pool');
    const release = store.acquireLock(path.join(runtimeData, 'account-main.lock'));
    try {
      assert.match((await admin('/accounts/main/toggle', { enabled: false }, 409)).body.error, /其他进程/);
      assert.equal(store.rawState('', 'pool'), before);
    } finally { release(); }
  });
  await test('账号热停用、重新启用和在线添加', async () => {
    await admin('/accounts/second/toggle', { enabled: false });
    await until(() => !store.readJson(statusFile)?.accounts.find((account) => account.id === 'second')?.running);
    await admin('/accounts/second/toggle', { enabled: true });
    await until(() => store.readJson(statusFile)?.accounts.find((account) => account.id === 'second')?.ready);
    fixture('third');
    update((pool) => { pool.accounts.push(account('third')); });
    await until(() => store.readJson(statusFile)?.accounts.filter((account) => account.ready).length === 3);
    assert(hellos.has('device_third'));
    assert((await admin('/overview')).body.accounts.every((account) => account.ready));
  });
  function accountProcesses(id) {
    return runtimeChildren(store.readJson(statusFile).pid).filter((pid) => {
      try {
        return fs.readFileSync(`/proc/${pid}/environ`, 'utf8').split('\0')
          .includes(`CAPY_RELAY_DATA=${path.join(runtimeData, 'accounts', id)}`);
      } catch (error) { if (error.code === 'ENOENT') return false; throw error; }
    }).sort((a, b) => a - b);
  }
  await test('设备通道断线后重新连接并恢复调度，无需重启账号进程', async () => {
    const state = () => store.readJson(statusFile)?.accounts.find((account) => account.id === 'second');
    const before = accountProcesses('second');
    assert.equal(before.length, 2);
    const socket = hellos.get('device_second');
    socket.close(1011, 'fixture disconnect');
    await until(() => state()?.ready === false);
    await until(() => hellos.get('device_second') !== socket && state()?.ready === true);
    assert.deepEqual(accountProcesses('second'), before);
  });
  await test('账号接口崩溃后自动恢复，其他账号持续可用', async () => {
    const goPid = store.readJson(statusFile).pid;
    const before = accountProcesses('second');
    assert.equal(before.length, 2);
    const otherProcesses = runtimeChildren(goPid).filter((pid) => !before.includes(pid));
    const serverPid = before.find((pid) => fs.readFileSync(`/proc/${pid}/cmdline`, 'utf8').split('\0')
      .some((argument) => argument === '--role=account'));
    assert(serverPid, '未找到测试账号的接口进程');
    process.kill(serverPid, 'SIGKILL');
    await until(() => store.readJson(statusFile)?.accounts.find((account) => account.id === 'second')?.ready === false);
    const response = await requestChat();
    assert.equal(response.status, 200);
    assert.equal((await response.json()).choices[0].message.content, 'mock reply');
    assert.notEqual([...jams.values()].at(-1).account, 'second');
    await until(() => store.readJson(statusFile)?.accounts.filter((account) => account.ready).length === 3, 20000);
    const after = accountProcesses('second');
    assert.equal(after.length, 2);
    for (const pid of before) assert(!store.alive(pid), `旧账号进程仍存活 ${pid}`);
    for (const pid of otherProcesses) assert(store.alive(pid), `其他账号进程退出 ${pid}`);
  });
  await test('账号子进程的 Capy API 请求经 Go IP 代理池转发', async () => {
    const proxyUser = 'pool-test-user';
    const proxyPassword = 'pool-test-pass';
    const proxyURL = `http://${encodeURIComponent(proxyUser)}:${encodeURIComponent(proxyPassword)}@${new URL(proxyBase).host}`;
    const { body: configured } = await admin('/proxies', { name: '本地 API 出口', url: proxyURL }, 201);
    assert.equal(configured.enabled, true);
    const before = proxyObservations.length;
    const response = await requestChat();
    assert.equal(response.status, 200);
    assert.equal((await response.json()).choices[0].message.content, 'mock reply');
    const routed = proxyObservations.slice(before).find((item) => item.path.startsWith('/app/orgs/'));
    assert(routed, 'Capy chat API request did not pass through the configured proxy');
    assert.equal(routed.authorization, `Basic ${Buffer.from(`${proxyUser}:${proxyPassword}`).toString('base64')}`);
    assert.equal(fs.statSync(store.DB_FILE).mode & 0o777, 0o600);
    assert.equal(fs.existsSync(path.join(runtimeData, 'proxies.json')), false);
    await admin(`/proxies/${configured.id}/toggle`, { enabled: false });
  });
  await test('运行中撤销密钥后旧密钥立即失效', async () => {
    await admin(`/keys/${runtimeKeyId}/toggle`, { enabled: false });
    const response = await fetch(runtimeBase + '/v1/models', { headers: { authorization: `Bearer ${runtimeKey}` } });
    assert.equal(response.status, 401);
    await response.text();
  });
  await test('SIGTERM 回收所有账号进程、状态文件和运行锁', async () => {
    const goPid = store.readJson(statusFile).pid;
    const pids = runtimeChildren(goPid);
    assert.equal(pids.length, 6);
    await stop(runtime, 12000);
    assert(!fs.existsSync(statusFile));
    for (const pid of pids) assert(!store.alive(pid), `子进程仍存活 ${pid}`);
    store.acquireLock(path.join(runtimeData, 'pool-runtime.lock'))();
  });
  console.log(`\n${results.length}/${results.length} 号池测试通过`);
} finally {
  await stopGateways();
  for (const agent of agents) {
    for (const socket of agent.clients) socket.terminate();
    await new Promise((resolve) => agent.close(resolve));
  }
  for (const server of servers.reverse()) {
    server.closeAllConnections();
    await new Promise(resolve => server.close(resolve));
  }
  fs.rmSync(temp, { recursive: true, force: true });
}
