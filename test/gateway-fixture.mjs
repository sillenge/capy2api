import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { writeFileSync } from 'node:fs';
import path from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';

export const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const children = new Set();

export async function until(action, timeout = 10000) {
  const end = Date.now() + timeout;
  while (Date.now() < end) {
    const result = await action();
    if (result) return result;
    await delay(30);
  }
  throw new Error('等待测试条件超时');
}

export function startGateway(cwd, env) {
  const command = spawn(path.join(cwd, 'start.sh'), [], { cwd, env, stdio: ['ignore', 'pipe', 'pipe'] });
  children.add(command);
  command.output = '';
  for (const stream of [command.stdout, command.stderr]) {
    stream.on('data', chunk => { command.output += chunk; });
  }
  command.closed = once(command, 'close').then(([code]) => {
    children.delete(command);
    return code;
  });
  return command;
}

export async function launchGateway(temp, data, browserTest, tunnelURL = 'ws://127.0.0.1:1') {
  const config = path.join(temp, 'config.json');
  writeFileSync(config, JSON.stringify({ host: '127.0.0.1', port: 0, browserTest }), { mode: 0o600 });
  const command = startGateway(root, {
    ...process.env, CAPY_RELAY_DATA: data, CAPY_CONFIG_FILE: '', CAPY_ADMIN_CONFIG: config,
    CAPY_PROXY_BIND: '127.0.0.1:0', CAPY_TUNNEL_URL: tunnelURL, CAPY_SYSTEM_PROXY: 'off',
    CAPY2API_REALTIME: '0', CAPY2API_API_BASE: process.env.CAPY_CLERK_BASE || 'http://127.0.0.1:1',
    CAPY2API_CLERK_FAPI: process.env.CAPY_CLERK_BASE || 'http://127.0.0.1:1',
  });
  command.gateway = true;
  await until(() => {
    if (command.exitCode !== null) throw new Error(command.output);
    return command.output.includes('Go 网关已启动');
  });
  command.base = command.output.match(/管理网页 (http:\/\/[^\s]+)\/admin/)[1];
  command.setupToken = command.output.match(/#setup=(\S+)/)?.[1];
  return command;
}

export async function stop(command, timeout = 10000) {
  command.kill('SIGTERM');
  let timer;
  try {
    const code = await Promise.race([command.closed, new Promise((_, reject) => {
      timer = setTimeout(() => reject(new Error('Go 主服务退出超时')), timeout);
    })]);
    assert.equal(code, command.gateway ? 0 : 143, command.output);
    assert.ok(!command.output.includes('WARNING: DATA RACE'), command.output);
  } finally { clearTimeout(timer); }
}

export async function stopGateways() {
  for (const command of children) {
    try { await stop(command); } catch { command.kill('SIGKILL'); await command.closed; }
  }
}
