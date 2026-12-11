import assert from 'node:assert/strict';
import fs from 'node:fs';
import { until } from '../gateway-fixture.mjs';

export async function testBatch({ test, request, jobUntil, completed, store, base, account, secondAccount, key }) {
  await test('密钥批量启停和删除，重复 ID 只执行一次，失效未影响其他密钥', async () => {
    const first = (await request('/keys', { name: '批量测试一' }, { status: 201 })).value;
    const second = (await request('/keys', { name: '批量测试二' }, { status: 201 })).value;
    const ids = [first.id, second.id];
    const health = (secret) => fetch(base + '/health', { headers: { authorization: `Bearer ${secret}` } });
    await request('/keys/batch', { action: 'disable', ids }, { status: 403, headers: { 'x-csrf-token': '' } });
    await request('/keys/batch', { action: 'reconnect', ids }, { status: 400 });
    await request('/keys/batch', { action: 'delete', ids: [first.id, '../invalid'] }, { status: 400 });
    assert.equal((await health(first.secret)).status, 200);
    const { value: disabled } = await request('/keys/batch', { action: 'disable', ids: [...ids, first.id, 'missing'] });
    assert.deepEqual(new Set(disabled.succeeded), new Set(ids));
    assert.equal(disabled.succeeded.length, 2);
    assert.deepEqual(disabled.failed.map((item) => item.id), ['missing']);
    for (const secret of [first.secret, second.secret]) assert.equal((await health(secret)).status, 401);
    assert.equal((await health(key.secret)).status, 200);
    const { value: enabled } = await request('/keys/batch', { action: 'enable', ids });
    assert.equal(enabled.succeeded.length, 2);
    for (const secret of [first.secret, second.secret]) assert.equal((await health(secret)).status, 200);
    const { value: deleted } = await request('/keys/batch', { action: 'delete', ids });
    assert.equal(deleted.succeeded.length, 2);
    for (const secret of [first.secret, second.secret]) assert.equal((await health(secret)).status, 401);
    assert.equal((await health(key.secret)).status, 200);
  });
  await test('账号批量重连、启停和删除，跳过正在登录的账号并撤销绑定密钥', async () => {
    const { value: retry } = await request('/account-login', { accountId: account, cookie: '__client=relogin-cookie' }, { status: 202 });
    await completed(retry.id);
    const cancelled = store.loadPool().accounts.find((row) => row.email === 'shutdown@example.com');
    const running = (await request('/account-login', { email: 'batch-busy@example.com' }, { status: 202 })).value;
    await jobUntil(running.id, (job) => job.state === 'code');
    const ids = [account, secondAccount];
    const localKey = (id) => store.runtimeConfig(id)?.localKey;
    const revision = (id) => store.loadPool().accounts.find((row) => row.id === id).revision;
    const before = await until(() => {
      const keys = ids.map(localKey);
      return keys.every(Boolean) && keys;
    });
    const revisions = ids.map(revision);
    await request('/accounts/batch', { action: 'delete', ids: [] }, { status: 400 });
    const { value: reconnected } = await request('/accounts/batch', { action: 'reconnect', ids: [...ids, running.accountId, cancelled.id] });
    assert.equal(reconnected.succeeded.length, 2);
    assert.deepEqual(new Set(reconnected.failed.map((item) => item.id)), new Set([running.accountId, cancelled.id]));
    assert.deepEqual(ids.map(revision), revisions.map((value) => value + 1));
    await until(() => ids.every((id, index) => localKey(id) && localKey(id) !== before[index]));
    const { value: disabled } = await request('/accounts/batch', { action: 'disable', ids });
    assert.equal(disabled.succeeded.length, 2);
    assert.ok(store.loadPool().accounts.filter((row) => ids.includes(row.id)).every((row) => !row.enabled));
    const { value: enabled } = await request('/accounts/batch', { action: 'enable', ids: [...ids, cancelled.id] });
    assert.equal(enabled.succeeded.length, 2);
    assert.deepEqual(enabled.failed.map((item) => item.id), [cancelled.id]);
    const { value: deleted } = await request('/accounts/batch', { action: 'delete', ids: [...ids, cancelled.id, running.accountId] });
    assert.equal(deleted.succeeded.length, 3);
    assert.deepEqual(deleted.failed.map((item) => item.id), [running.accountId]);
    assert.equal(deleted.revokedKeys, 1);
    assert.equal(deleted.warnings, undefined);
    for (const id of ids) assert.equal(fs.existsSync(store.accountDir(id)), false);
    const overview = (await request('/overview')).value;
    assert.deepEqual(overview.accounts.map((item) => item.id), [running.accountId]);
    assert.ok(overview.keys.some((item) => item.accountId === null));
    assert.equal((await fetch(base + '/health', { headers: { authorization: `Bearer ${key.secret}` } })).status, 401);
    await jobUntil(running.id, (job) => job.state === 'code');
    await request(`/jobs/${running.id}/cancel`, {});
    await request('/accounts/batch', { action: 'delete', ids: [running.accountId] });
  });
}
