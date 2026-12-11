import { $ } from '../ui.js';
import { inbox, inboxKey, mailIndexes } from './profiles.js';
import { recordMailboxFailure } from './status.js';
import { mailboxField, mailboxInput, testMailbox } from './fields.js';
import { renderMailboxList, updateMailSelection } from './list.js';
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
  const running = Boolean(inbox.controller || inbox.batch);
  const prompting = Boolean(inbox.batch?.onLogin);
  const formLocked = prompting ? Boolean(inbox.controller) : running;
  $('mail-index-refresh').disabled = running;
  $('mail-index-config').disabled = running;
  $('mailbox-test-config').disabled = formLocked;
  $('mailbox-test-submit').disabled = formLocked;
  $('mail-connect-saved').disabled = formLocked;
  $('mailbox-test-stop').hidden = !inbox.controller || prompting;
  $('mail-login-prompt').hidden = !prompting;
  $('mail-login-skip').disabled = formLocked;
  if (inbox.view === 'info') $('mailbox-test-submit').textContent = prompting ? '登录并继续' : '连接并打开收件箱';
  mailboxField('user', testMailbox).readOnly = prompting;
  updateMailSelection();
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
  $('mailbox-test-status').textContent = inbox.view === 'info' ? '已停止连接' : '测试已停止';
});

function renderMailboxTestEvent(event, useSavedToken, automatic) {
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
    if (event.index) onAcceptMailIndex(event.index, event.inboxId, useSavedToken, automatic);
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
    $('mailbox-test-status').textContent = inbox.view === 'info' ? '邮箱连接失败' : '测试未通过';
    if (!$('mail-detail').hidden) $('mail-body').textContent = event.message;
    if (inbox.view === 'inbox') {
      $('mail-index-feedback').hidden = false;
      $('mail-index-feedback').textContent = event.message;
    }
    $('mailbox-test-error').textContent = event.folder ? `${event.message}（${event.folder}）` : event.message;
  }
}
$('mail-connect-saved').addEventListener('click', () => {
  if (inbox.view !== 'info') return;
  loadMailbox({ email: $('mailbox-test-email').value, mode: 'index', remember: true, useSavedToken: true });
});
$('mailbox-test-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  if (inbox.view === 'inbox') return;
  const info = inbox.view === 'info';
  loadMailbox({ email: $('mailbox-test-email').value, mode: info ? 'index' : $('mailbox-test-mode').value, remember: info, mailbox: mailboxInput(testMailbox) });
});

export async function loadMailbox(payload, { automatic = false, savedLogin } = {}) {
  const onLogin = inbox.batch?.onLogin;
  if (inbox.controller || (inbox.batch && !onLogin)) return;
  const key = inbox.selected;
  const box = mailIndexes.get(key);
  if (onLogin && (inbox.view !== 'info' || !payload.remember || payload.email !== box?.user || payload.mailbox?.user)) return;
  const controller = new AbortController();
  inbox.controller = controller;
  let outcome = 'failed';
  const tracked = payload.mode === 'index' && key;
  if (tracked) {
    inbox.connecting = key;
    renderMailboxList();
  }
  clearMailboxTestResult();
  function showInboxProgress() {
    $('mail-index-feedback').hidden = false;
    $('mail-index-feedback').textContent = payload.useSavedToken ? '正在登录邮箱并刷新邮件…' : '正在刷新邮件…';
  }
  if (inbox.view === 'inbox' && payload.mode === 'index') showInboxProgress();
  syncConnectionControls();
  if (inbox.view !== 'inbox') $('mailbox-test-status').textContent = inbox.view === 'info' ? '正在连接邮箱…' : '正在启动测试…';
  const readMailbox = () => streamMailbox(payload, controller.signal, event => {
    if (controller.signal.aborted) return;
    if ((onLogin || automatic) && event.type === 'complete') {
      if (!event.inboxId || event.index?.user?.toLowerCase() !== box.user.toLowerCase() ||
          (payload.inboxId && event.inboxId !== payload.inboxId) ||
          (box.host && inboxKey(event.index) !== key)) throw new Error('未收到对应邮箱的邮件列表');
    }
    if (tracked && event.type === 'error') recordMailboxFailure(key, event, payload.inboxId);
    renderMailboxTestEvent(event, payload.useSavedToken, automatic);
    if (event.type === 'complete') outcome = 'success';
  });
  try {
    try { await readMailbox(); }
    catch (error) {
      if (!savedLogin || error.status !== 409 || controller.signal.aborted) throw error;
      recordMailboxFailure(key, error, payload.inboxId);
      payload = savedLogin;
      showInboxProgress();
      await readMailbox();
    }
  } catch (error) {
    if (controller.signal.aborted) return;
    const disconnected = payload.inboxId && error.status === 409;
    if (tracked || disconnected) {
      recordMailboxFailure(key, error, payload.inboxId);
      if (!tracked) renderMailboxList();
    }
    renderMailboxTestEvent({ type: 'error', message: disconnected ? '邮箱未连接，请在「邮箱信息」中重新连接。' : error.message });
  } finally {
    if (inbox.controller === controller) {
      stopConnection();
      onLogin?.(outcome);
    }
  }
}
