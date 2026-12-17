import { syncBrowserMailboxes } from '../registration-account.js';
import { clearMailDetail, renderMailIndex, syncActiveInbox } from './messages.js';
import { inbox, mailIndexes } from './profiles.js';

export const mailboxLabels = {
  unconfigured: '⚪ 未保存令牌',
  pending: '⚪ 未读取',
  loading: '🔵 读取中',
  ready: '🟢 已读取',
  failed: '🔴 读取失败',
};

export function mailboxState(key, box) {
  // Pending work overlays the previous result so cancelling needs no rollback.
  if (key === inbox.connecting) return 'loading';
  if (box.failure) return 'failed';
  if (!box.hasRefreshToken) return 'unconfigured';
  return box.messages ? 'ready' : 'pending';
}

export function mailboxStatus(key, box) {
  const state = mailboxState(key, box);
  if (state === 'loading') return { label: mailboxLabels.loading };
  if (state === 'ready') {
    const count = box.messages ? `${box.messages.length} 封 · ` : '';
    return { label: mailboxLabels.ready, detail: `${count}${box.host}:${box.port}` };
  }
  if (state === 'failed') return { label: mailboxLabels.failed, detail: box.failure };
  if (state === 'unconfigured') return { label: mailboxLabels.unconfigured, detail: '请导入带 Refresh Token 的 Outlook 邮箱' };
  return { label: mailboxLabels[state], detail: box.notice };
}

export function recordMailboxFailure(key, error) {
  const box = mailIndexes.get(key);
  if (!box) return;
  delete box.notice;
  box.failure = error.message || '请稍后重试';
  if (key === inbox.selected && inbox.view === 'inbox' && !box.messages) {
    clearMailDetail();
    syncActiveInbox();
    renderMailIndex();
  }
  syncBrowserMailboxes();
}
