import { mailIndexes, checkedMailboxes, savedMailboxes, inbox, inboxKey, storeMailIndex, restoreMailboxList } from './profiles.js';
import { syncBrowserMailboxes } from '../registration-account.js';
import { $, toast } from '../ui.js';
import { renderMailboxList, bindMailboxList } from './list.js';
import { renderMailIndex, indexSearch, indexFilter, clearMailDetail, bindMessages, syncActiveInbox } from './messages.js';
import { state } from '../state.js';
import { api } from '../api.js';
import { mailboxInput, testMailbox, clearMailboxSecrets, mailboxField, selectMailboxAuth, updateMailboxFields, accountMailbox } from './fields.js';
import { stopConnection, clearMailboxTestResult, loadMailbox, onMailIndex } from './connection.js';
import { runBatchLogin, stopBatchLogin } from './reconnect.js';

let inboxRestore;
const defaultOutlookHost = 'outlook.office365.com';

export function clearInboxes() {
  inboxRestore = null;
  resetMailboxTest();
  mailIndexes.clear();
  checkedMailboxes.clear();
  savedMailboxes.clear();
  syncBrowserMailboxes();
  inbox.selected = '';
  $('mail-status-filter').value = '';
  $('mail-addresses').value = '';
  $('mail-import-result').textContent = '';
  renderMailboxList();
  renderMailIndex();
}

function mergeInboxProfiles(profiles) {
  for (const box of profiles) {
    const key = inboxKey(box);
    const address = box.user.toLowerCase();
    mailIndexes.delete(address);
    if (checkedMailboxes.delete(address)) checkedMailboxes.add(key);
    if (mailIndexes.get(key)?.inboxId !== box.inboxId) mailIndexes.set(key, box);
    if (inbox.selected === address) inbox.selected = key;
  }
}

export async function restoreInboxes() {
  const session = state.csrf;
  const pending = inboxRestore = Promise.allSettled([restoreMailboxList(session), api('/inboxes')]);
  const [saved, grants] = await pending;
  if (inboxRestore !== pending || state.csrf !== session) return;
  inboxRestore = null;
  if (saved.status === 'fulfilled') {
    for (const profile of saved.value) {
      const key = profile.user.toLowerCase();
      savedMailboxes.set(key, profile);
      if (!mailIndexes.has(key)) mailIndexes.set(key, { ...profile });
    }
  } else toast('恢复已导入邮箱失败：' + saved.reason.message);
  if (grants.status === 'fulfilled') mergeInboxProfiles(grants.value);
  else toast('恢复已登录邮箱失败：' + grants.reason.message);
  const browsing = state.tab === 'mail-index' && inbox.view === 'inbox' && !inbox.controller && !inbox.batch;
  if (!inbox.selected && (state.tab !== 'mail-index' || browsing)) inbox.selected = mailIndexes.keys().next().value || '';
  syncBrowserMailboxes();
  if (browsing) {
    prepareMailboxForm('inbox');
    refreshSelectedMailbox();
  } else renderMailboxList();
}

export function refreshSelectedMailbox() {
  if (state.tab !== 'mail-index' || inbox.view !== 'inbox' || inboxRestore || inbox.controller || inbox.batch) return;
  if (!inbox.selected && mailIndexes.size) {
    inbox.selected = mailIndexes.keys().next().value;
    prepareMailboxForm('inbox');
  }
  const box = mailIndexes.get(inbox.selected);
  if (!box) return;
  // Saved Outlook authorization is only valid for the default IMAP endpoint.
  const canUseSaved = !box.host || (box.host.toLowerCase() === defaultOutlookHost && box.port === 993);
  const savedLogin = canUseSaved && savedMailboxes.get(box.user.toLowerCase())?.hasRefreshToken
    ? { email: box.user, mode: 'index', remember: true, useSavedToken: true }
    : null;
  if (box.inboxId) loadMailbox({ mode: 'index', inboxId: box.inboxId }, { automatic: true, savedLogin });
  else if (savedLogin) loadMailbox(savedLogin, { automatic: true });
}

function selectMailbox(key, view = inbox.view) {
  resetMailboxTest();
  inbox.selected = key;
  prepareMailboxForm(view);
}

export function changeMailView(view) {
  if (state.tab !== 'mail-index' || view === inbox.view) return;
  if (view === 'test' && !state.settings.developerMode) return;
  resetMailboxTest();
  prepareMailboxForm(view);
}
$('mail-inbox-button').addEventListener('click', () => changeMailView('inbox'));
$('mail-info-button').addEventListener('click', () => changeMailView('info'));
$('mailbox-test-button').addEventListener('click', () => changeMailView('test'));
function acceptMailIndex(index, inboxId, useSavedToken, automatic) {
  if (!inbox.batch && !automatic) $('mail-import-result').textContent = '';
  const key = inboxKey(index);
  const previous = mailIndexes.get(key);
  mailIndexes.delete(index.user.toLowerCase());
  if (checkedMailboxes.delete(index.user.toLowerCase())) checkedMailboxes.add(key);
  const config = useSavedToken
    ? { ...savedMailboxes.get(index.user.toLowerCase()), auth: 'oauth2', folders: ['INBOX'], tenant: 'common' }
    : inbox.view === 'inbox' && previous ? previous : mailboxInput(testMailbox);
  storeMailIndex(key, index, inboxId, config);
  syncBrowserMailboxes();
  inbox.selected = key;
  clearMailboxSecrets(testMailbox);
  if (automatic) {
    syncActiveInbox();
    renderMailboxList();
    renderMailIndex();
  } else prepareMailboxForm('inbox');
}

export function prepareMailboxForm(view, email = '', mailbox = {}) {
  const browsing = view === 'inbox';
  const inWorkspace = view !== 'shortcut';
  const diagnostic = view === 'test' || view === 'shortcut';
  inbox.view = view;
  for (const [id, name] of [['mail-inbox-button', 'inbox'], ['mail-info-button', 'info'], ['mailbox-test-button', 'test']]) {
    $(id).classList.toggle('active', view === name);
    $(id).setAttribute('aria-pressed', String(view === name));
  }
  $('mailbox-mode-label').hidden = !diagnostic;
  $('mail-index').hidden = !browsing;
  $('mailbox-test-form').hidden = browsing;
  $('mailbox-test-stop').textContent = diagnostic ? '停止测试' : '停止连接';
  $('mailbox-test-submit').textContent = diagnostic ? '开始测试' : '连接并打开收件箱';
  const box = inWorkspace && mailIndexes.get(inbox.selected);
  $('mail-connection-intro').textContent = diagnostic
    ? '独立检查邮箱，不注册 Capy 账号、不保存邮箱凭据。'
    : '连接成功后，授权只保留在当前管理会话的服务端内存中。移出邮箱、退出登录、会话过期或服务重启即清除。';
  $('mail-connect-saved').hidden = view !== 'info' || !box || !savedMailboxes.get(box.user.toLowerCase())?.hasRefreshToken;
  if (!$('mail-connect-saved').hidden) {
    $('mail-connection-intro').textContent = 'Refresh Token 已加密保存。使用已保存的令牌连接时仅访问默认 Outlook 收件箱，不使用下方手填配置。若令牌失效，请重新导入四列数据。';
  }
  syncActiveInbox();
  if (inWorkspace) {
    email = box?.user || '';
    if (box?.provider) mailboxField('provider', testMailbox).value = box.provider;
    if (box?.clientId) mailboxField('clientId', testMailbox).value = box.clientId;
    if (box?.tenant) mailboxField('tenant', testMailbox).value = box.tenant;
    if (box?.host) mailbox = { host: box.host, port: box.port, folders: box.folders, auth: box.auth };
    renderMailboxList();
  }
  if (browsing) {
    indexSearch.value = '';
    indexFilter.value = 'inbox';
    renderMailIndex();
  }
  $('mailbox-test-email').value = email;
  $('mailbox-test-email').readOnly = Boolean(box);
  if (inWorkspace) selectMailboxAuth(testMailbox, $('mailbox-test-email'));
  for (const [name, value] of Object.entries(mailbox)) mailboxField(name, testMailbox).value = value;
  updateMailboxFields(testMailbox, true);
}

// Only the shortcut inside the account editor needs a nested dialog.
$('test-account-mailbox').addEventListener('click', () => {
  if (!state.settings.developerMode) return;
  prepareMailboxForm('shortcut', $('account-email').value, mailboxInput(accountMailbox));
  $('mailbox-test-dialog').append($('mailbox-test-form'));
  $('mailbox-test-dialog').showModal();
});
$('mailbox-test-dialog').addEventListener('close', () => {
  resetMailboxTest();
  $('mail-index').before($('mailbox-test-form'));
});

export function resetMailboxTest() {
  stopBatchLogin();
  stopConnection();
  clearMailboxForm();
}

function clearMailboxForm() {
  inbox.active = null;
  clearMailDetail();
  $('mailbox-test-form').reset();
  clearMailboxTestResult();
}

function showLoginForm(key) {
  clearMailboxForm();
  inbox.selected = key;
  prepareMailboxForm('info');
}

$('mail-login-checked').addEventListener('click', () => {
  runBatchLogin([...checkedMailboxes], $('mail-force').checked, showLoginForm);
});
bindMailboxList(selectMailbox, key => runBatchLogin([key], true, showLoginForm));
bindMessages(loadMailbox, changeMailView);
onMailIndex(acceptMailIndex);
