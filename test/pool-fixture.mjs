// Test-only fixture helpers. Production pool writes go through Go's Store.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { DatabaseSync } from 'node:sqlite';

function readJson(file) {
  try { return JSON.parse(fs.readFileSync(file, 'utf8')); }
  catch (error) { if (error.code === 'ENOENT') return null; throw error; }
}
function privateJson(file, data) {
  fs.mkdirSync(path.dirname(file), { recursive: true, mode: 0o700 });
  const tmp = file + '.fixture-tmp';
  fs.writeFileSync(tmp, JSON.stringify(data) + '\n', { mode: 0o600 });
  fs.renameSync(tmp, file);
}
function acquireLock(file) {
  const fd = fs.openSync(file, 'a', 0o600);
  const result = spawnSync('flock', ['-n', '3'], { stdio: ['ignore', 'ignore', 'pipe', fd] });
  if (result.status !== 0) { fs.closeSync(fd); throw new Error('其他进程持有锁'); }
  return () => fs.closeSync(fd);
}
function hashKey(secret) { return createHash('sha256').update(secret).digest('hex'); }
export function fixture(data) {
  const dbFile = path.join(data, 'capy-proxy.sqlite3');
  const withDB = (fn, readOnly = false) => {
    const db = new DatabaseSync(dbFile, { readOnly });
    try { db.exec('PRAGMA busy_timeout = 5000'); return fn(db); }
    finally { db.close(); }
  };
  const raw = (db, scope, name) => {
    const row = db.prepare('SELECT payload FROM state_documents WHERE scope = ? AND name = ?').get(scope, name);
    return row ? Buffer.from(row.payload).toString('utf8') : null;
  };
  const write = (db, scope, name, value) => db.prepare(`INSERT INTO state_documents(scope, name, payload) VALUES (?, ?, ?)
    ON CONFLICT(scope, name) DO UPDATE SET payload = excluded.payload, version = state_documents.version + 1`)
    .run(scope, name, Buffer.from(JSON.stringify(value)));
  const rawState = (scope, name) => withDB((db) => raw(db, scope, name), true);
  const readState = (scope, name) => JSON.parse(rawState(scope, name));
  function runtimeConfig(id) {
    const pid = readJson(path.join(data, 'pool-status.json'))?.pid;
    if (!pid) return null;
    try {
      for (const tid of fs.readdirSync(`/proc/${pid}/task`)) {
        try {
          for (const child of fs.readFileSync(`/proc/${pid}/task/${tid}/children`, 'utf8').trim().split(/\s+/).filter(Boolean)) {
            try {
              const env = fs.readFileSync(`/proc/${child}/environ`, 'utf8').split('\0');
              if (!env.includes(`CAPY_ACCOUNT_ID=${id}`)) continue;
              const config = env.find((entry) => entry.startsWith('CAPY_CONFIG_FILE='));
              if (config) return readJson(config.slice('CAPY_CONFIG_FILE='.length));
            } catch (error) {
              // During a hot restart a child may be visible before exec finishes.
              // Leave it to the caller's bounded readiness wait to retry.
              if (!['ENOENT', 'ESRCH', 'EACCES'].includes(error.code)) throw error;
            }
          }
        } catch (error) { if (!['ENOENT', 'ESRCH'].includes(error.code)) throw error; }
      }
    } catch (error) { if (!['ENOENT', 'ESRCH'].includes(error.code)) throw error; }
    return null;
  }
  return {
    POOL_DIR: data, POOL_FILE: path.join(data, 'pool.json'), DB_FILE: dbFile, accountDir: (id) => path.join(data, 'accounts', id),
    readJson, privateJson, acquireLock, hashKey, rawState, readState, runtimeConfig,
    loadPool: () => readState('', 'pool'),
    writeState: (scope, name, value) => withDB((db) => write(db, scope, name, value)),
    execSQL: (sql) => withDB((db) => db.exec(sql)),
    authenticate: (pool, secret) => pool.keys.find((k) => k.enabled && k.hash === hashKey(secret)) ?? null,
    editPool(edit) {
      withDB((db) => {
        db.exec('BEGIN IMMEDIATE');
        const pool = JSON.parse(raw(db, '', 'pool'));
        assert.ok(pool);
        edit(pool);
        write(db, '', 'pool', pool);
        db.exec('COMMIT');
      });
    },
    alive(pid) { try { process.kill(pid, 0); return true; } catch { return false; } },
  };
}
