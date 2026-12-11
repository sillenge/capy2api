import { syncBrowserMailboxes } from '../registration-account.js';
import { clearMailDetail, renderMailIndex, syncActiveInbox } from './messages.js';
import { inbox, mailIndexes } from './profiles.js';

export const mailboxLabels = {
  disconnected: '⚪ 未连接',
  connecting: '🔵 连接中',
  connected: '🟢 已连接',
  failed: '🔴 连接失败',
};

export function mailboxState(key, box) {
  // Pending work overlays the previous result so cancelling needs no rollback.
  if (key === inbox.connecting || key === inbox.batch?.current) return 'connecting';
  if (box.failure) return 'failed';
  return box.inboxId ? 'connected' : 'disconnected';
}

export function mailboxStatus(key, box) {
  const state = mailboxState(key, box);
  if (state === 'connecting') return { label: mailboxLabels.connecting };
  if (state !== 'connected') return { label: mailboxLabels[state], detail: box.failure || box.notice };
  const count = box.messages ? `${box.messages.length} 封 · ` : '';
  return { label: mailboxLabels.connected, detail: `${count}${box.host}:${box.port}` };
}

export function recordMailboxFailure(key, error, inboxId) {
  const box = mailIndexes.get(key);
  if (!box || (inboxId && inboxId !== box.inboxId)) return;
  if (!inboxId || error.status !== 409) {
    delete box.notice;
    box.failure = error.message || '请稍后重试';
    if (box.inboxId) syncBrowserMailboxes();
    return;
  }
  box.notice = '原连接已失效，请在「邮箱信息」中重新连接。';
  delete box.failure;
  delete box.updated;
  delete box.inboxId;
  delete box.messages;
  if (key === inbox.selected && inbox.view === 'inbox') {
    clearMailDetail();
    syncActiveInbox();
    renderMailIndex();
  }
  syncBrowserMailboxes();
}
