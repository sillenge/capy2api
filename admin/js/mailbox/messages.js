import { $, formatDate, rowText, formatCount, action } from '../ui.js';
import { inbox, mailIndexes } from './profiles.js';

let onLoadMailbox, onChangeMailView;
export function bindMessages(load, changeView) {
  onLoadMailbox = load;
  onChangeMailView = changeView;
}

export const indexFilter = $('mail-index-filter');
export const indexSearch = $('mail-index-search');
export function syncActiveInbox() {
  const id = mailIndexes.get(inbox.selected)?.inboxId;
  inbox.active = inbox.view === 'inbox' && id ? { inboxId: id } : null;
  $('mail-index-refresh').hidden = !inbox.active;
  $('mail-index-config').hidden = Boolean(inbox.active);
  $('mail-index-feedback').hidden = true;
}

export function clearMailDetail() {
  $('mail-detail').hidden = true;
  $('mail-index-rows').hidden = false;
  $('mail-subject').textContent = '';
  $('mail-sender').textContent = '';
  $('mail-body').textContent = '';
}
$('mail-close').addEventListener('click', () => {
  if (inbox.controller) $('mailbox-test-stop').click();
  clearMailDetail();
});

function openMessage(mail) {
  if (inbox.controller || inbox.batch) return;
  if (!inbox.active) {
    onChangeMailView('info');
    $('mailbox-test-error').textContent = '请重新连接当前邮箱，再打开邮件。';
    $('mailbox-test-email').focus();
    return;
  }
  $('mail-index-rows').hidden = true;
  $('mail-detail').hidden = false;
  $('mail-subject').textContent = mail.subject || '（无主题）';
  $('mail-sender').textContent = `${mail.from || '未知发件人'} · ${formatDate(mail.received)}`;
  if (mail.size > 1048576) {
    $('mail-body').textContent = '邮件超过 1 MiB，请前往原邮箱查看。';
    return;
  }
  $('mail-body').textContent = '正在读取正文…';
  onLoadMailbox({ ...inbox.active, mode: 'message', ref: { folder: mail.folder, validity: mail.validity, uid: Number(mail.uid) } });
}

export function renderMailIndex() {
  const rows = $('mail-index-rows');
  rows.replaceChildren();
  const box = mailIndexes.get(inbox.selected);
  if (!box?.messages) {
    $('mail-index-count').textContent = box?.inboxId ? '点击「刷新邮件」查看最新收件箱。' : '请前往「邮箱信息」配置并连接邮箱。';
    return;
  }
  const search = indexSearch.value.trim().toLowerCase();
  for (const mail of box.messages) {
    if (!`${mail.from} ${mail.subject || ''}`.toLowerCase().includes(search)) continue;
    if (indexFilter.value === 'inbox' && mail.archived) continue;
    if (indexFilter.value === 'archive' && !mail.archived) continue;
    if (indexFilter.value === 'star' && !mail.starred) continue;
    if (indexFilter.value === 'unread' && mail.seen) continue;
    const row = document.createElement('div');
    row.className = 'mail-index-row';
    const subject = document.createElement('button');
    subject.type = 'button';
    subject.className = 'mail-subject';
    subject.addEventListener('click', () => openMessage(mail));
    row.append(subject);
    rowText(subject, `${mail.starred ? '★ ' : ''}${mail.subject || '（无主题）'}`,
      `${mail.from || '未知发件人'} · ${mail.folder} · ${formatDate(mail.received)} · ${formatCount(mail.size)} B · ${mail.seen ? '已读' : '未读'}${mail.archived ? ' · 已归档' : ''}`);
    action(row, mail.starred ? '取消星标' : '星标', () => { mail.starred = !mail.starred; renderMailIndex(); });
    action(row, mail.archived ? '恢复' : '归档', () => { mail.archived = !mail.archived; renderMailIndex(); });
    rows.append(row);
  }
  $('mail-index-count').textContent = `显示 ${rows.childElementCount} / ${box.messages.length} 封 · 更新于 ${formatDate(box.updated)}`;
}
$('mail-index-refresh').addEventListener('click', () => {
  if (!inbox.active?.inboxId || inbox.controller || inbox.batch) return;
  clearMailDetail();
  onLoadMailbox({ ...inbox.active, mode: 'index' });
});
$('mail-index-config').addEventListener('click', () => onChangeMailView('info'));
indexSearch.addEventListener('input', renderMailIndex);
indexFilter.addEventListener('change', renderMailIndex);
