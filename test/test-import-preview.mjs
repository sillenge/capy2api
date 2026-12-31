// 可选的管理页交互回归：只加载本地 Go 服务的静态资源，所有 API 均为模拟响应。
import { spawn } from 'node:child_process';
import { mkdtempSync } from 'node:fs';
import { rm, readFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createServer } from 'node:http';
import { once } from 'node:events';
import { launchGateway, stopGateways } from './gateway-fixture.mjs';

async function runPreview(base, profile, width) {
  const html = (await (await fetch(base + '/admin')).text()).replace('/admin/app.js', '/preview/run.js');
  const server = createServer(async (req, res) => {
    if (req.url === '/result') {
      let body = '';
      for await (const chunk of req) body += chunk;
      res.end();
      server.emit('result', body);
    } else if (req.url === '/') res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' }).end(html);
    else if (/^\/preview\/[a-z]+\.js$/.test(req.url)) {
      const script = await readFile(new URL('.' + req.url, import.meta.url));
      res.writeHead(200, { 'Content-Type': 'text/javascript' }).end(script);
    } else if (/^\/admin\/[a-z/-]+\.(js|css)$/.test(req.url)) {
      const asset = await fetch(base + req.url);
      res.writeHead(asset.status, { 'Content-Type': asset.headers.get('content-type') }).end(await asset.text());
    } else res.writeHead(404).end();
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const chrome = spawn(process.env.CAPY_TEST_CHROME || 'google-chrome', [
    '--headless', `--window-size=${width},950`, '--disable-background-networking', `--user-data-dir=${profile}`, `http://127.0.0.1:${server.address().port}/`,
  ], { stdio: 'ignore' });
  try {
    const [result] = await Promise.race([
      once(server, 'result', { signal: AbortSignal.timeout(10000) }),
      once(chrome, 'exit').then(() => { throw new Error('Chrome 提前退出'); }),
    ]);
    if (result !== 'PASS') throw new Error(result);
    console.log(`✓ ${width}px 仪表盘、导航、账号与密钥、模型、日志、用量、主题、设置、邮箱、导入与注册交互`);
  } finally {
    server.close();
    if (chrome.kill()) await once(chrome, 'exit');
  }
}

const dir = mkdtempSync(join(tmpdir(), 'capy-preview-'));
try {
  const { base } = await launchGateway(dir, join(dir, 'store'));
  await runPreview(base, join(dir, 'desktop'), 1440);
  await runPreview(base, join(dir, 'mobile'), 420);
} finally {
  await stopGateways();
  // Chrome helpers may still be flushing profile files after the main process exits.
  await rm(dir, { recursive: true, force: true, maxRetries: 5 });
}
