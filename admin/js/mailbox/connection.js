import { $ } from '../ui.js';
import { inbox, mailIndexes } from './profiles.js';
import { recordMailboxFailure } from './status.js';
import { mailboxInput, testMailbox } from './fields.js';
import { renderMailboxList } from './list.js';
import { streamMailbox } from '../api.js';

let onAcceptMailIndex;
export function onMailIndex(handler) { onAcceptMailIndex = handler; }

export function clearMailboxTestResult() {
  $('mailbox-test-status').textContent = '';
  $('mailbox-test-error').textContent = '';
  $('mailbox-test-send-hint').hidden = true;
  $('mailbox-test-steps').replaceChildren();
  $('mailbox-test-steps').hidden = true;
  $('mailbox-test-scan').textContent = '';
  $('mailbox-test-scan').hidden = true;
  $('mailbox-test-result').hidden = true;
  $('mailbox-test-code').textContent = '';
  $('mailbox-test-qr').removeAttribute('src');
}

export function syncConnectionControls() {
  const running = Boolean(inbox.controller);
  $('mail-index-refresh').disabled = running;
  $('mailbox-test-config').disabled = running;
  $('mailbox-test-submit').disabled = running;
  $('mailbox-test-stop').hidden = !running;
}

export function stopConnection() {
  inbox.controller?.abort();
  inbox.controller = null;
  if (inbox.connecting) {
    inbox.connecting = null;
    renderMailboxList();
  }
  syncConnectionControls();
}
$('mailbox-test-stop').addEventListener('click', () => {
  stopConnection();
  $('mailbox-test-send-hint').hidden = true;
  $('mailbox-test-status').textContent = '测试已停止';
});

function renderMailboxTestEvent(event, automatic) {
  if (event.type === 'stage') {
    const item = document.createElement('li');
    item.textContent = event.folder ? `${event.message}：${event.folder}` : event.message;
    $('mailbox-test-steps').append(item);
    $('mailbox-test-steps').hidden = false;
    $('mailbox-test-status').textContent = item.textContent;
  } else if (event.type === 'ready') {
    $('mailbox-test-status').textContent = event.message;
    $('mailbox-test-send-hint').hidden = false;
    $('mailbox-test-scan').textContent = '尚未发现新邮件。';
    $('mailbox-test-scan').hidden = false;
  } else if (event.type === 'scan') {
    const { seen, wrongRecipient, stale, tooLarge, notVerification, noCode, readErrors } = event.scan;
    $('mailbox-test-scan').textContent = `检查到新邮件：${seen}。收件人不匹配：${wrongRecipient}；日期不符：${stale}；邮件过大：${tooLarge}；不像 Capy 验证邮件：${notVerification}；未识别出验证码或二维码：${noCode}；IMAP 读取或解析错误：${readErrors}。`;
  } else if (event.type === 'complete') {
    $('mailbox-test-send-hint').hidden = true;
    $('mailbox-test-status').textContent = event.folder ? `${event.message} 收信文件夹：${event.folder}` : event.message;
    if (event.index) onAcceptMailIndex(event.index, automatic);
    if (event.detail) {
      $('mail-subject').textContent = event.detail.subject || '（无主题）';
      $('mail-body').textContent = event.detail.text || '此邮件没有可显示的文本正文。';
    }
    const showQR = Boolean(event.qr) && ['image/png', 'image/jpeg'].includes(event.qrType);
    $('mailbox-test-result').hidden = !event.code && !showQR;
    $('mailbox-test-code-label').hidden = !event.code;
    $('mailbox-test-code').textContent = event.code || '';
    $('mailbox-test-qr-panel').hidden = !showQR;
    if (showQR) $('mailbox-test-qr').src = `data:${event.qrType};base64,${event.qr}`;
  } else if (event.type === 'error') {
    $('mailbox-test-send-hint').hidden = true;
    $('mailbox-test-status').textContent = '测试未通过';
    if (!$('mail-detail').hidden) $('mail-body').textContent = event.message;
    if (inbox.view === 'inbox') {
      $('mail-index-feedback').hidden = false;
      $('mail-index-feedback').textContent = event.message;
    }
    $('mailbox-test-error').textContent = event.folder ? `${event.message}（${event.folder}）` : event.message;
  }
}
$('mailbox-test-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  if (inbox.view === 'inbox') return;
  loadMailbox({ email: $('mailbox-test-email').value, mode: $('mailbox-test-mode').value, mailbox: mailboxInput(testMailbox) });
});

export async function loadMailbox(payload, { automatic = false } = {}) {
  if (inbox.controller) return;
  const key = inbox.selected;
  const box = mailIndexes.get(key);
  if (payload.mode === 'index' && (!box || !box.hasRefreshToken)) return;
  const controller = new AbortController();
  inbox.controller = controller;
  let outcome = 'failed';
  const tracked = payload.mode === 'index' && key;
  if (tracked) {
    inbox.connecting = key;
    renderMailboxList();
  }
  clearMailboxTestResult();
  if (inbox.view === 'inbox' && payload.mode === 'index') {
    $('mail-index-feedback').hidden = false;
    $('mail-index-feedback').textContent = '正在使用已保存的 Outlook 令牌刷新邮件…';
  }
  if (inbox.view !== 'inbox') $('mailbox-test-status').textContent = '正在启动测试…';
  syncConnectionControls();
  try {
    await streamMailbox(payload, controller.signal, event => {
      if (controller.signal.aborted) return;
      if (automatic && event.type === 'complete' && event.index && box &&
          event.index.user?.toLowerCase() !== box.user.toLowerCase()) {
        throw new Error('未收到对应邮箱的邮件列表');
      }
      if (tracked && event.type === 'error') recordMailboxFailure(key, event);
      renderMailboxTestEvent(event, automatic);
      if (event.type === 'complete') outcome = 'success';
    });
  } catch (error) {
    if (controller.signal.aborted) return;
    if (tracked) recordMailboxFailure(key, error);
    renderMailboxTestEvent({ type: 'error', message: error.message }, automatic);
  } finally {
    if (inbox.controller === controller) stopConnection();
  }
  return outcome;
}
