import { api, streamMailbox } from '../api.js';
import { $ } from '../ui.js';
import { mailboxState, recordMailboxFailure } from './status.js';
import { checkedMailboxes, inbox, inboxKey, mailIndexes, storeMailIndex } from './profiles.js';
import { renderMailboxList } from './list.js';
import { renderMailIndex, syncActiveInbox } from './messages.js';
import { stopConnection, syncConnectionControls } from './connection.js';
import { clearMailboxSecrets, testMailbox } from './fields.js';
import { syncBrowserMailboxes } from '../registration-account.js';

const result = $('mail-import-result');
function finish(batch, stopped) {
  const { success, failed, skipped, total } = batch;
  const summary = stopped ? `已停止登录 · 未完成 ${total - success - failed - skipped}` : '批量登录完成';
  result.textContent = `${summary} · 成功 ${success} · 失败 ${failed} · 跳过 ${skipped}`;
  inbox.batch = null;
  syncConnectionControls();
  renderMailboxList();
}

export function stopBatchLogin() {
  const batch = inbox.batch;
  if (!batch) return;
  batch.controller.abort();
  if (batch.onLogin) {
    stopConnection();
    clearMailboxSecrets(testMailbox);
    $('mailbox-test-status').textContent = '';
    batch.onLogin();
  }
  finish(batch, true);
}

// Only restore an unambiguous connection already available to this admin.
async function restoreConnection(key, box, batch) {
  batch.profiles ??= api('/inboxes');
  const profiles = await batch.profiles;
  if (batch.controller.signal.aborted) return;
  const matches = profiles.filter(profile => box.host ? inboxKey(profile) === key :
    profile.user.toLowerCase() === box.user.toLowerCase());
  if (matches.length > 1) throw new Error('有多个同名邮箱，请在「邮箱信息」中指定服务器。');
  return matches[0];
}

async function restoreOne(key, box, batch) {
  const { signal } = batch.controller;
  let complete;
  try {
    const profile = box.inboxId ? box : await restoreConnection(key, box, batch);
    if (signal.aborted) return;
    if (!profile?.inboxId) {
      batch.pending.push([key, box]);
      return;
    }
    const { inboxId } = profile;
    const restoredKey = inboxKey(profile);
    if (restoredKey !== key && mailIndexes.has(restoredKey)) { batch.skipped++; return; }
    batch.current = key;
    renderMailboxList();
    await streamMailbox({ mode: 'index', inboxId }, signal, event => {
      if (event.type === 'error') throw new Error(event.message);
      if (event.type === 'complete') complete = event;
    });
    if (signal.aborted) return;
    if (complete?.inboxId !== inboxId || !complete.index || inboxKey(complete.index) !== restoredKey) {
      throw new Error('未收到对应邮箱的邮件列表');
    }
    storeMailIndex(restoredKey, complete.index, inboxId, profile);
    if (restoredKey !== key) {
      mailIndexes.delete(key);
      if (checkedMailboxes.delete(key)) checkedMailboxes.add(restoredKey);
      if (inbox.selected === key) inbox.selected = restoredKey;
      key = restoredKey;
    }
    if (!box.inboxId || box.failure) syncBrowserMailboxes();
    batch.success++;
  } catch (error) {
    if (signal.aborted) return;
    if (error.status === 409) {
      if (box.inboxId) recordMailboxFailure(key, error, box.inboxId);
      batch.pending.push([key, box]);
      return;
    }
    recordMailboxFailure(key, error, box.inboxId);
    batch.failed++;
    return;
  } finally {
    batch.current = null;
  }
  if (key === inbox.selected && inbox.view === 'inbox') {
    syncActiveInbox();
    renderMailIndex();
  }
}

$('mail-login-stop').addEventListener('click', stopBatchLogin);
$('mail-login-skip').addEventListener('click', () => {
  if (!inbox.controller) inbox.batch?.onLogin?.('skipped');
});

export async function runBatchLogin(keys, force, showForm) {
  if (inbox.batch || !keys.length || (inbox.controller && !inbox.connecting)) return;
  const selected = new Set(keys);
  const targets = [...mailIndexes].filter(([key, box]) => {
    if (!selected.has(key)) return false;
    const state = mailboxState(key, box);
    return state === 'disconnected' || (force && state === 'failed');
  });
  const total = selected.size;
  $('mail-force').checked = false;
  const batch = { controller: new AbortController(), total, success: 0, failed: 0, skipped: total - targets.length, pending: [] };
  inbox.batch = batch;
  syncConnectionControls();
  if (targets.length) renderMailboxList();
  try {
    // A foreground connection owns the form until it finishes or is cancelled.
    if (targets.length && inbox.controller) {
      result.textContent = '等待当前连接结束…';
      const wait = AbortSignal.any([inbox.controller.signal, batch.controller.signal]);
      await new Promise(resolve => wait.addEventListener('abort', resolve, { once: true }));
    }
    for (const [i, [key, box]] of targets.entries()) {
      if (batch.controller.signal.aborted) return;
      if (mailIndexes.get(key) !== box) { batch.skipped++; continue; }
      const progress = `${i + 1}/${targets.length}：${box.user}`;
      result.textContent = `正在登录 ${progress}`;
      await restoreOne(key, box, batch);
    }
    // Restore all available grants before asking for individual authorization.
    for (const [i, [key, box]] of batch.pending.entries()) {
      if (batch.controller.signal.aborted) return;
      if (mailIndexes.get(key) !== box) { batch.skipped++; continue; }
      const step = `${i + 1}/${batch.pending.length}`;
      result.textContent = `等待登录 ${step}：${box.user}`;
      $('mail-login-step').textContent = `待授权 ${step} · 登录后自动继续。`;
      const outcome = await new Promise(resolve => {
        batch.onLogin = resolve;
        showForm(key);
        syncConnectionControls();
      });
      batch.onLogin = null;
      if (batch.controller.signal.aborted) return;
      clearMailboxSecrets(testMailbox);
      batch[outcome]++;
    }
  } finally {
    if (inbox.batch === batch) finish(batch, false);
  }
}
