import assert from 'node:assert/strict';
import { adminScripts } from '../admin-assets.mjs';

export async function testAssets({ test, base }) {
  await test('管理页安全加载，支持日夜主题切换并记住选择', async () => {
    const adminAssets = new Map();
    for (const asset of ['/admin', '/admin/', '/admin/style.css']) {
      const response = await fetch(base + asset);
      assert.equal(response.status, 200);
      assert.match(response.headers.get('content-security-policy'), /frame-ancestors 'none'/);
      assert.equal(response.headers.get('cache-control'), 'no-store');
      const body = await response.text();
      assert.ok(body.length > 0);
      if (asset === '/admin' || asset === '/admin/style.css') adminAssets.set(asset, body);
    }
    const html = adminAssets.get('/admin');
    const appScript = await adminScripts(base);
    const styles = adminAssets.get('/admin/style.css');
    assert.equal((html.match(/data-theme-toggle/g) || []).length, 2, '登录页和侧栏都应提供主题开关');
    assert.match(html, /id="login-timeline"/);
    assert.match(html, /id="job-history-dialog"/);
    assert.match(appScript, /进度详情/);
    assert.match(html, /id="mailbox-test-button"/);
    assert.match(html, /id="test-account-mailbox"/);
    assert.match(html, /id="mailbox-test-steps"/);
    assert.match(appScript, /\/mailbox-test/);
    assert.match(html, /id="accounts-select-all"/);
    assert.match(html, /id="keys-select-all"/);
    assert.match(html, /data-batch="accounts" data-action="reconnect"/);
    assert.match(appScript, /capy-admin-theme/);
    assert.match(appScript, /prefers-color-scheme:\s*dark/);
    assert.match(appScript, /localStorage\.setItem/);
    assert.match(appScript, /dataset\.theme/);
    assert.match(styles, /:root\[data-theme="dark"\]/);
    assert.match(styles, /color-scheme:\s*dark/);
    assert.match(styles, /--primary-text:/, '夜间主按钮文字需要保持可读对比度');
    for (const name of ['unknown.json', 'views/auth.html', 'styles/base.css', 'js/private.js', 'js/demo-mode.js']) {
      assert.equal((await fetch(`${base}/admin/${name}`)).status, 404, name);
    }
  });
}
