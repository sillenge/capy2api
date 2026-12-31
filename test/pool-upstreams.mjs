import assert from 'node:assert/strict';
import http from 'node:http';
import { once } from 'node:events';
import { WebSocketServer } from 'ws';

export async function poolUpstreams(agents, servers) {
  const ws = new WebSocketServer({ port: 0, host: '127.0.0.1' });
  agents.push(ws);
  const hellos = new Map();
  ws.on('connection', (socket) => socket.on('message', (bytes, binary) => {
    if (!binary) {
      const frame = JSON.parse(bytes.toString());
      if (frame.type === 'hello') {
        assert.deepEqual(frame.workspaces, []);
        assert.equal(frame.drive, false);
        assert.equal(frame.streamId, undefined);
        socket.deviceId = frame.deviceId;
        socket.worktreeBase = frame.worktreeBase;
        socket.send(JSON.stringify({ type: 'session-config', backingId: 'test' }));
      } else if (frame.type === 'workspaces-changed') {
        assert.deepEqual(frame.workspaces, []);
        socket.announced = true;
      } else if (frame.type === 'ready') {
        assert.equal(socket.announced, true);
        hellos.set(socket.deviceId, socket);
      }
    }
  }));
  await once(ws, 'listening');
  const observedRequests = [];
  const heartbeatStatus = new Map();
  const heartbeatCount = new Map();
  const jams = new Map();
  const realtime = new WebSocketServer({ port: 0, host: '127.0.0.1' });
  agents.push(realtime);
  realtime.on('connection', (socket) => {
    let token;
    socket.on('message', (bytes) => {
      const frame = JSON.parse(bytes.toString());
      if (frame.type === 'auth') { token = frame.token; return; }
      assert.equal(frame.type, 'subscribe');
      assert.equal(frame.scopes.length, 1);
      const jamId = frame.scopes[0].slice(4);
      const jam = jams.get(jamId);
      assert.equal(token, `fake-${jam.account}`);
      if (jam.modelId !== 'fixture/live') return socket.close();
      const send = (event, id = jamId) => socket.send(JSON.stringify({ type: 'delta', jamId: id, delta: { type: 'llm-event', event } }));
      send({ type: 'text-delta', text: 'wrong jam' }, 'other');
      send({ type: 'reasoning-delta', text: 'step' });
      send({ type: 'text-delta', text: 'mo' });
      send({ type: 'tool-input-start', id: 'answer', name: 'message_user' });
      send({ type: 'tool-input-delta', id: 'answer', text: '{"text":"mock' });
      socket.close(1011, 'fixture partial response');
    });
  });
  await once(realtime, 'listening');
  const upstream = http.createServer(async (req, res) => {
    observedRequests.push([req.method, req.url]);
    const tokenPath = /^\/v1\/client\/sessions\/sess_([a-z]+)\/tokens$/.exec(new URL(req.url, 'http://localhost').pathname);
    if (tokenPath) {
      res.end(JSON.stringify({ jwt: `fake-${tokenPath[1]}` }));
      return;
    }
    if (req.url === '/app/me') {
      const id = req.headers.authorization?.replace('Bearer fake-', '');
      heartbeatCount.set(id, (heartbeatCount.get(id) || 0) + 1);
      res.writeHead(heartbeatStatus.get(id) || 200, { 'content-type': 'application/json' });
      res.end('{}');
      return;
    }
    const jamPath = /^\/app\/orgs\/org_([a-z]+)\/jams(?:\/(jam_[0-9A-Z]+)(\/events)?)?$/.exec(new URL(req.url, 'http://localhost').pathname);
    if (jamPath) {
      const [, account, jamId, events] = jamPath;
      if (req.method === 'POST' && !jamId) {
        const chunks = [];
        for await (const chunk of req) chunks.push(chunk);
        const body = JSON.parse(Buffer.concat(chunks));
        jams.set(body.jamId, { account, modelId: body.model?.modelId, message: body.message, title: body.title });
        return res.end(JSON.stringify({ id: body.jamId }));
      }
      const jam = jams.get(jamId);
      if (req.method === 'GET' && jam?.account === account) {
        if (jam.modelId === 'fixture/tools') {
          const tool = { id: 'tool', kind: 'assistant', state: 'committed', payload: { blocks: [
            { type: 'tool_use', toolName: 'read', toolCallId: 'call_read', args: { path: 'example.txt' } },
          ] } };
          const items = [tool];
          if (jam.complete) items.push({ id: 'end', kind: 'assistant', state: 'committed', payload: { blocks: [
            { type: 'tool_use', toolName: 'message_user', args: { state: 'final', text: 'tool received' } },
          ] } });
          return res.end(JSON.stringify(events ? { items } : { runStatus: jam.complete ? 'idle' : 'working' }));
        }
        if (jam.modelId === 'fixture/workspace') {
          const data = events ? { items: jam.complete ? [{ id: 'answer', kind: 'assistant', state: 'committed',
            payload: { blocks: [{ type: 'text', text: 'workspace ready' }], usage: { inputTokens: 8, outputTokens: 2 } } }] : [] }
            : { runStatus: jam.complete ? 'idle' : 'working', status: 'active' };
          return res.end(JSON.stringify(data));
        }
        if (events && jam.modelId === 'fixture/live' && !jam.complete) {
          return res.end(JSON.stringify({ items: [] }));
        }
        // The DeepSeek model answers with the word the proxy rewrites, plus a
        // longer word that must stay untouched.
        const replyText = jam.modelId === 'deepseek/deepseek-v4.1-flash-ads' ? '我是Capy，Capybara 不动' : 'mock reply';
        const data = events ? { items: [{ id: 'event-1', kind: 'assistant', payload: { usage: { inputTokens: 12, outputTokens: 5 }, blocks: [
          { type: 'tool_use', toolName: 'message_user', toolCallId: 'mock-answer', args: { text: replyText } },
        ] } }] } : { servedModel: { modelId: jam.modelId } };
        return res.end(JSON.stringify(data));
      }
    }
    res.writeHead(404).end();
  });
  servers.push(upstream);
  upstream.listen(0, '127.0.0.1');
  await once(upstream, 'listening');
  const upstreamBase = `http://127.0.0.1:${upstream.address().port}`;
  const proxyObservations = [];
  const proxyServer = http.createServer((req, res) => {
    let target;
    try { target = new URL(req.url); } catch { res.writeHead(400).end(); return; }
    if (target.origin !== upstreamBase) { res.writeHead(403).end(); return; }
    proxyObservations.push({ method: req.method, path: target.pathname, authorization: req.headers['proxy-authorization'] || '' });
    const headers = { ...req.headers, host: target.host };
    delete headers['proxy-authorization'];
    const forwarded = http.request(target, { method: req.method, headers }, (response) => {
      res.writeHead(response.statusCode, response.headers);
      response.pipe(res);
    });
    forwarded.on('error', () => { if (!res.headersSent) res.writeHead(502); res.end(); });
    req.pipe(forwarded);
  });
  servers.push(proxyServer);
  proxyServer.listen(0, '127.0.0.1');
  await once(proxyServer, 'listening');
  const proxyBase = `http://127.0.0.1:${proxyServer.address().port}`;
  return { ws, realtime, hellos, observedRequests, heartbeatStatus, heartbeatCount, jams, upstreamBase, proxyBase, proxyObservations };
}
