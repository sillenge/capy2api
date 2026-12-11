import assert from 'node:assert/strict';
import { readdirSync } from 'node:fs';

// Check every shipped browser module against the actual HTTP allowlist.
export async function adminScripts(base) {
  const files = readdirSync(new URL('../admin/js/', import.meta.url), { recursive: true });
  const names = ['app.js', ...files.filter(file => file.endsWith('.js')).map(file => `js/${file}`)];
  const scripts = await Promise.all(names.map(async name => {
    const response = await fetch(`${base}/admin/${name}`);
    assert.equal(response.status, 200, name);
    assert.match(response.headers.get('content-type'), /^text\/javascript/);
    assert.equal(response.headers.get('cache-control'), 'no-store');
    assert.match(response.headers.get('content-security-policy'), /frame-ancestors 'none'/);
    const text = await response.text();
    assert.ok(text.length, name);
    return text;
  }));
  return scripts.join('\n');
}
