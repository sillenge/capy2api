import { mailIndexes, checkedMailboxes, savedMailboxes, inbox, storeMailIndex, restoreMailboxList } from './profiles.js';
import { syncBrowserMailboxes } from '../registration-account.js';
import { $, toast } from '../ui.js';
import { renderMailboxList, bindMailboxList } from './list.js';
import { renderMailIndex, indexSearch, indexFilter, clearMailDetail, bindMessages, syncActiveInbox } from './messages.js';
import { state } from '../state.js';
import { mailboxInput, testMailbox, clearMailboxSecrets, mailboxField, selectMailboxAuth, updateMailboxFields, accountMailbox } from './fields.js';
import { stopConnection, clearMailboxTestResult, loadMailbox, onMailIndex } from './connection.js';

let inboxRestore;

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

export async function restoreInboxes() {
  const session = state.csrf;
  const pending = inboxRestore = restoreMailboxList(session);
  let saved;
  try { saved = await pending; }
  catch (error) {
    if (inboxRestore === pending && state.csrf === session) {
      inboxRestore = null;
      toast('恢复已导入邮箱失败：' + error.message);
    }
    return;
  }
  if (inboxRestore !== pending || state.csrf !== session) return;
  inboxRestore = null;
  for (const profile of saved) {
    const key = profile.user.toLowerCase();
    savedMailboxes.set(key, profile);
    if (!mailIndexes.has(key)) mailIndexes.set(key, { ...profile });
    else Object.assign(mailIndexes.get(key), profile);
  }
  const browsing = state.tab === 'mail-index' && inbox.view === 'inbox' && !inbox.controller;
  if (!inbox.selected && (state.tab !== 'mail-index' || browsing)) inbox.selected = mailIndexes.keys().next().value || '';
  syncBrowserMailboxes();
  if (browsing) {
    prepareMailboxForm('inbox');
    refreshSelectedMailbox();
  } else renderMailboxList();
}

export function refreshSelectedMailbox() {
  if (state.tab !== 'mail-index' || inbox.view !== 'inbox' || inboxRestore || inbox.controller) return;
  if (!inbox.selected && mailIndexes.size) {
    inbox.selected = mailIndexes.keys().next().value;
    prepareMailboxForm('inbox');
  }
  const box = mailIndexes.get(inbox.selected);
  if (!box || !box.hasRefreshToken) {
    renderMailboxList();
    return;
  }
  loadMailbox({ mode: 'index', email: box.user }, { automatic: true });
}

function selectMailbox(key, view = inbox.view) {
  resetMailboxTest();
  inbox.selected = key;
  prepareMailboxForm(view);
  if (view === 'inbox') refreshSelectedMailbox();
}

export function changeMailView(view) {
  if (state.tab !== 'mail-index' || view === inbox.view) return;
  if (view === 'test' && !state.settings.developerMode) return;
  resetMailboxTest();
  prepareMailboxForm(view);
}
$('mail-inbox-button').addEventListener('click', () => changeMailView('inbox'));
$('mailbox-test-button').addEventListener('click', () => changeMailView('test'));

function acceptMailIndex(index, automatic) {
  if (!automatic) $('mail-import-result').textContent = '';
  const key = index.user.toLowerCase();
  const profile = savedMailboxes.get(key) || mailIndexes.get(key) || {};
  storeMailIndex(key, index, profile);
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
  for (const [id, name] of [['mail-inbox-button', 'inbox'], ['mailbox-test-button', 'test']]) {
    $(id).classList.toggle('active', view === name || (view === 'shortcut' && name === 'test'));
    $(id).setAttribute('aria-pressed', String(view === name || (view === 'shortcut' && name === 'test')));
  }
  $('mailbox-mode-label').hidden = !diagnostic;
  $('mail-index').hidden = !browsing;
  $('mailbox-test-form').hidden = browsing;
  $('mailbox-test-stop').textContent = '停止测试';
  $('mailbox-test-submit').textContent = '开始测试';
  const box = inWorkspace && mailIndexes.get(inbox.selected);
  $('mail-connection-intro').textContent = '独立检查邮箱，不注册 Capy 账号、不保存邮箱凭据。';
  syncActiveInbox();
  if (inWorkspace) {
    email = box?.user || '';
    if (box?.provider) mailboxField('provider', testMailbox).value = box.provider;
    if (box?.clientId) mailboxField('clientId', testMailbox).value = box.clientId;
    if (box?.tenant) mailboxField('tenant', testMailbox).value = box.tenant;
    if (box?.host) {
      mailbox = { host: box.host, port: box.port, folders: box.folders };
      if (box.auth) mailbox.auth = box.auth;
    }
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
  for (const [name, value] of Object.entries(mailbox)) {
    if (value !== undefined && value !== null) mailboxField(name, testMailbox).value = value;
  }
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
  stopConnection();
  clearMailboxForm();
}

function clearMailboxForm() {
  inbox.active = null;
  clearMailDetail();
  $('mailbox-test-form').reset();
  clearMailboxTestResult();
}

bindMailboxList(selectMailbox);
bindMessages(loadMailbox, changeMailView);
onMailIndex(acceptMailIndex);
