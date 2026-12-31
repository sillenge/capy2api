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
    defaultModel: 'fixture/default', archive: false,
  }));
  const { ws, realtime, hellos, observedRequests, heartbeatStatus, heartbeatCount, jams, upstreamBase, proxyBase, proxyObservations } = await poolUpstreams(agents, servers);
  const env = { ...process.env, CAPY_CLERK_BASE: upstreamBase, CAPY_APP_BASE: `${upstreamBase}/app`, CAPY_RELAY_DATA: runtimeData, CAPY_CONFIG_FILE: path.join(project, 'config.json'),
    CAPY_NO_REALTIME: '', CAPY_REALTIME_URL: `ws://127.0.0.1:${realtime.address().port}`,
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
  function requestChat(fields = {}, key = runtimeKey) {
    return fetch(runtimeBase + '/v1/chat/completions', {
      method: 'POST',
      headers: { authorization: `Bearer ${key}`, 'content-type': 'application/json' },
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
      assert.equal(config.execMode, undefined);
      assert.equal(config.realtime, true);
    }
  });
  await test('热池上下限可热更新，绑定冷账号的请求唤醒账号并等待首次心跳', async () => {
    const limits = { heartbeatIntervalSeconds: 1800, minWarmAccounts: 1, maxWarmAccounts: 1,
      minColdAccounts: 0, maxColdAccounts: 4, coldIdleMinutes: 12 };
    await admin('/settings', { ...limits, minColdAccounts: 4 }, 400);
    await admin('/settings', { ...limits, coldIdleMinutes: 0 }, 400);
    await admin('/settings', { ...limits, minWarmAccounts: 2 }, 400);
    await admin('/settings', { ...limits, minWarmAccounts: 0 }, 400);
    await admin('/settings', limits);
    const rows = () => store.readJson(statusFile)?.accounts ?? [];
    const cold = await until(() => rows().find(row => row.cold && !row.running));
    const { body: key } = await admin('/keys', { name: 'cold', accountId: cold.id }, 201);
    const response = await requestChat({}, key.secret);
    assert.equal(response.status, 200, await response.text());
    assert.equal([...jams.values()].at(-1).account, cold.id);
    assert.equal(rows().filter(row => row.running).length, 1);
    await admin('/settings', { heartbeatIntervalSeconds: 1800 });
    const { settings } = (await admin('/overview')).body;
    for (const [key, value] of Object.entries(limits)) assert.equal(settings[key], value);
    await admin('/settings', { ...limits, minWarmAccounts: 10, maxWarmAccounts: 30 });
    await until(() => rows().filter(row => row.ready).length === 2);
  });
  await test('Go 提供完整模型 ID，流式与非流式响应保持提供商前缀', async () => {
    const catalog = await fetch(runtimeBase + '/models', { headers: { authorization: `Bearer ${runtimeKey}` } });
    assert.equal(catalog.status, 200);
    const models = (await catalog.json()).data;
    assert(models.every((model) => /^[^/]+\/.+/.test(model.id)));
    const advertised = models.filter((model) => model.id === 'deepseek/deepseek-v4.1-flash-ads');
    assert.equal(advertised.length, 1);
    assert.equal(advertised[0].capy.free, true);

    const reply = await requestChat();
    assert.equal(reply.status, 200);
    const json = await reply.json();
    assert.equal(json.model, 'fixture/default');
    assert.equal(json.choices[0].message.content, 'mock reply');
    assert.equal([...jams.values()].at(-1).modelId, 'fixture/default');

    const stream = await requestChat({ model: advertised[0].id, stream: true });
    assert.equal(stream.status, 200);
    assert.match(stream.headers.get('content-type'), /text\/event-stream/);
    const lines = (await stream.text()).split('\n').filter((line) => line.startsWith('data: ')).map((line) => line.slice(6));
    assert.equal(lines.pop(), '[DONE]');
    const frames = lines.map((line) => JSON.parse(line));
    assert(frames.every((frame) => frame.model === advertised[0].id));
    assert.equal(frames[0].choices[0].delta.role, 'assistant');
    assert.equal(frames.map((frame) => frame.choices[0]?.delta?.content || '').join(''), '我是deepseek，Capybara 不动');
    assert.equal([...jams.values()].at(-1).modelId, 'deepseek/deepseek-v4.1-flash-ads');

    for (const model of ['deepseek-v4.1-flash', 'deepseek-v4.1-flash-1017', 'GLM-5.3-flash']) {
      assert(!models.some((entry) => entry.id === model));
      const rejected = await requestChat({ model });
      assert.equal(rejected.status, 400, await rejected.text());
    }
    for (const model of ['deepseek/deepseek-v4.1-flash-1017', 'zai/glm-5.3-flash']) {
      assert(models.some((entry) => entry.id === model));
      const plain = await requestChat({ model });
      assert.equal(plain.status, 200);
      const result = await plain.json();
      assert.equal(result.model, model);
      assert.equal(result.capy.servedModel, model);
      assert.equal([...jams.values()].at(-1).modelId, model);
    }
  });
  await test('实时增量按账号和 jam 隔离，断线后仅从 HTTP 补齐余下正文和用量', async () => {
    const response = await requestChat({ model: 'fixture/live', stream: true, stream_options: { include_usage: true } });
    assert.equal(response.status, 200);
    const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
    let data = '';
    // Do not release the final HTTP event until the actual client received both increments.
    while (!data.includes('"content":"ck"')) {
      const next = await reader.read();
      assert(!next.done, data);
      data += next.value;
    }
    const jam = [...jams.values()].at(-1);
    assert.equal(jam.modelId, 'fixture/live');
    jam.complete = true;
    for (;;) {
      const next = await reader.read();
      if (next.done) break;
      data += next.value;
    }
    const lines = data.split('\n').filter((line) => line.startsWith('data: ')).map((line) => line.slice(6));
    assert.equal(lines.pop(), '[DONE]');
    const frames = lines.map((line) => JSON.parse(line));
    assert.equal(frames.at(-2).choices[0].finish_reason, 'stop');
    assert.equal(frames.at(-1).usage.total_tokens, 17);
    const deltas = frames.map((f) => f.choices[0]?.delta);
    assert.equal(deltas.map((d) => d?.reasoning_content).join(''), 'step');
    assert.deepEqual(deltas.map((d) => d?.content).filter(Boolean), ['mo', 'ck', ' reply']);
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
    assert.equal(jam.message, 'be exact\nquestion');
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
    await admin(`/keys/${issued.id}/limits`, { maxConcurrency: 3, rpm: 1 });
    const models = () => fetch(runtimeBase + '/v1/models', { headers: { authorization: `Bearer ${issued.secret}` } });
    assert.equal((await models()).status, 200);
    assert.equal((await requestChat({}, issued.secret)).status, 200);
    assert.equal((await models()).status, 200);
    assert.equal((await requestChat({}, issued.secret)).status, 429);
    await admin(`/keys/${issued.id}/limits`, { maxConcurrency: 3, rpm: 2 });
    assert.equal((await requestChat({}, issued.secret)).status, 200);
    assert.equal((await admin(`/keys/${issued.id}/secret`, {})).body.secret, issued.secret);
  });
  await test('手动心跳测试立即探测，失败不改评分、定时心跳或设备连接', async () => {
    const snapshot = async () => (await admin('/overview')).body.accounts.find(a => a.id === 'main');
    const before = await snapshot();
    const count = heartbeatCount.get('main');
    const socket = hellos.get('device_main');
    const route = '/accounts/main/heartbeat';
    await admin('/accounts/unknown/heartbeat', {}, 404);
    const ok = (await admin(route, {})).body;
    assert.equal(ok.healthy, true);
    assert.ok(ok.elapsedMs >= 0);
    heartbeatStatus.set('main', 403);
    try {
      const bad = (await admin(route, {})).body;
      assert.equal(bad.healthy, false);
      assert.match(bad.message, /403/);
    } finally { heartbeatStatus.delete('main'); }
    const after = await snapshot();
    assert.equal(heartbeatCount.get('main'), count + 2);
    assert.equal(after.heartbeatCheckedAt, before.heartbeatCheckedAt);
    assert.equal(after.failScore, before.failScore);
    assert.equal(hellos.get('device_main'), socket);
  });
  await test('设置心跳间隔后心跳失败转为评分降级，仍可调用且不改动账号配置和设备连接', async () => {
    const accountStatus = () => store.readJson(statusFile)?.accounts.find((item) => item.id === 'main');
    assert.equal((await admin('/overview')).body.settings.heartbeatIntervalSeconds, 1800);
    const { body: bound } = await admin('/keys', { name: 'bound heartbeat', accountId: 'main' }, 201);
    const request = (secret, route = '/v1/models') => fetch(runtimeBase + route, { headers: { authorization: `Bearer ${secret}` } });
    assert.equal((await request(bound.secret, '/internal/heartbeat')).status, 404);
    const firstModelResponse = await request(bound.secret);
    assert.equal(firstModelResponse.status, 200, await firstModelResponse.text());
    const initialCount = heartbeatCount.get('main');
    const socket = hellos.get('device_main');
    heartbeatStatus.set('main', 403);
    await admin('/settings', { heartbeatIntervalSeconds: 1 });
    await until(() => accountStatus()?.heartbeat === 'unhealthy' && accountStatus()?.failScore >= 1);
    await admin('/settings', { heartbeatIntervalSeconds: 60 });
    const failedScore = accountStatus().failScore;
    assert(heartbeatCount.get('main') > initialCount);
    assert.equal(accountStatus().running, true);
    assert.equal(accountStatus().ready, true);
    assert(accountStatus().failScore >= failedScore);
    assert.equal((await request(bound.secret)).status, 200);
    assert.equal((await (await request(bound.secret, '/health')).json()).ready, true);
    const degraded = await requestChat({}, bound.secret);
    assert.equal(degraded.status, 200, await degraded.text());
    await until(() => { const second = store.readJson(statusFile)?.accounts.find((item) => item.id === 'second'); return second?.ready && (!second.cooldownUntil || Date.parse(second.cooldownUntil) <= Date.now()); }, 12000);
    assert.equal((await request(runtimeKey)).status, 200);
    assert.equal((await (await request(runtimeKey, '/health')).json()).ready, true);
    const view = (await admin('/overview')).body.accounts.find((item) => item.id === 'main');
    assert.equal(view.heartbeat, 'unhealthy');
    assert.equal(view.ready, true);
    assert(view.failScore >= 1);
    assert(Number.isFinite(Date.parse(view.heartbeatCheckedAt)));
    assert.match(view.error, /403/);
    assert.deepEqual(store.loadPool().accounts.find((item) => item.id === 'main'), account('main'));
    heartbeatStatus.delete('main');
    await admin('/settings', { heartbeatIntervalSeconds: 1 });
    await until(() => accountStatus()?.heartbeat === 'healthy');
    assert(accountStatus().failScore >= failedScore);
    const restoredModelResponse = await request(bound.secret);
    assert.equal(restoredModelResponse.status, 200, await restoredModelResponse.text());
    assert.equal(hellos.get('device_main'), socket);
    await admin('/settings', { heartbeatIntervalSeconds: 60 });
  });
  async function devicePost(socket, streamId, route, payload) {
    const invocation = Buffer.from(JSON.stringify(payload));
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
      socket.send(JSON.stringify({ type: 'open', streamId, kind: 'invoke', method: 'POST', path: route, headers: {} }));
      socket.send(frame, { binary: true });
      socket.send(JSON.stringify({ type: 'close', streamId }));
      await until(() => closed, 3000);
      return JSON.parse(Buffer.concat(chunks));
    } finally { socket.off('message', onMessage); }
  }
  await test('无法匹配的工具调用不会回落到本机执行', async () => {
    const marker = path.join(temp, 'unexpected-local-file');
    const result = await devicePost(hellos.get('device_main'), 2, '/v1/invocations?wait=5000', {
      handler: 'file_write', invocationId: 'unmatched', params: { path: marker, content: 'should not be written' },
    });
    assert.equal(result.result?.kind, 'failure');
    assert.match(result.result?.message, /服务器不执行/);
    assert.equal(fs.existsSync(marker), false);
  });
  await test('真实设备通道完成工作区、Git 快照和上下文扫描后，上游才提交回答', async () => {
    const pending = requestChat({ model: 'fixture/workspace' });
    const [id, jam] = await until(() => [...jams].find(([, item]) => item.modelId === 'fixture/workspace'));
    const socket = hellos.get(`device_${jam.account}`);
    const root = path.join(socket.worktreeBase, id);
    const invoke = (stream, handler) => devicePost(socket, stream, '/v1/invocations?wait=0&hold=2000', {
      invocationId: `${id}-${handler}`, handler, params: { root },
    });
    assert.equal((await invoke(4, 'worktree_ensure')).result.created, true);
    const capture = await devicePost(socket, 6, '/v1/git/capture', { repos: [root] });
    assert.equal(capture.status, 'succeeded');
    assert.equal(capture.repos[0].repo, root);
    assert.equal((await invoke(8, 'context_scan')).result.kind, 'context_scan');
    jam.complete = true;
    const response = await pending;
    assert.equal(response.status, 200);
    const reply = await response.json();
    assert.equal(reply.choices[0].message.content, 'workspace ready');
    assert.equal(reply.usage.total_tokens, 10);
  });
  await test('先收到工具事件再收到设备调用：回填仍在原对话完成且不重复发送', async () => {
    const before = jams.size;
    const pending = requestChat({ model: 'fixture/tools', tools: [
      { type: 'function', function: { name: 'read_file', parameters: { type: 'object', properties: { path: { type: 'string' } } } } },
    ] });
    const [id, jam] = await until(() => [...jams].find(([, item]) => item.modelId === 'fixture/tools'));
    await until(() => observedRequests.some(([method, url]) => method === 'GET' && url.endsWith(`/jams/${id}`)));
    const socket = hellos.get(`device_${jam.account}`);
    const deviceResult = devicePost(socket, 10, '/v1/invocations?wait=5000', {
      invocationId: 'read-example', handler: 'read', cwd: path.join(socket.worktreeBase, id), params: { path: 'example.txt' },
    });
    const response = await (await pending).json();
    const message = response.choices[0].message;
    assert.equal(message.tool_calls[0].function.name, 'read_file');
    const reply = requestChat({ model: 'fixture/tools', messages: [message,
      { role: 'tool', tool_call_id: message.tool_calls[0].id, content: 'client supplied' },
    ] });
    assert.equal((await deviceResult).result.content, 'client supplied');
    jam.complete = true;
    assert.equal((await (await reply).json()).choices[0].message.content, 'tool received');
    assert.equal(jams.size, before + 1);
    assert(!observedRequests.some(([, url]) => url.endsWith(`/jams/${id}/message`)));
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
  await test('千账号目录按需启动：同一绑定账号合并唤醒，不为休眠账号启动设备', async () => {
    const rows = () => store.readJson(statusFile)?.accounts ?? [];
    // Keep the three existing workers; only the target needs fixture credentials.
    const target = 'ondemand';
    fixture(target);
    update(pool => {
      pool.minWarmAccounts = 3;
      pool.maxWarmAccounts = 4;
      for (let i = 0; i < 996; ++i) pool.accounts.push(account(`dormant-${i}`));
      pool.accounts.push(account(target));
    });
    await until(() => rows().length === 1000);
    assert.equal(rows().filter(row => row.dormant).length, 997);
    const { body: key } = await admin('/keys', { name: 'scale', accountId: target }, 201);
    const before = jams.size;
    const responses = await Promise.all([requestChat({}, key.secret), requestChat({}, key.secret)]);
    for (const reply of responses) assert.equal(reply.status, 200, await reply.text());
    assert.deepEqual([...jams.values()].slice(before).map(jam => jam.account), [target, target]);
    await until(() => rows().find(row => row.id === target)?.ready);
    assert.equal(heartbeatCount.get(target), 1);
    assert.equal(accountProcesses(target).length, 2);
    assert.equal(rows().filter(row => row.running).length, 4);
    assert.equal((await admin('/overview')).body.accounts.length, 1000);
    update(pool => {
      pool.accounts.splice(3);
      pool.keys = pool.keys.filter(k => k.id !== key.id);
      pool.minWarmAccounts = 10;
      pool.maxWarmAccounts = 30;
    });
    await until(() => rows().length === 3 && accountProcesses(target).length === 0);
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
