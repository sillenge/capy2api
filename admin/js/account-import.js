import { fillAddressPicker } from './mailbox/profiles.js';
import { $, toast } from './ui.js';
import { state } from './state.js';
import { validSignupEmail, randomSignupPassword } from './signup-fields.js';
import { api } from './api.js';
import { continueJob } from './account-editor.js';
import { refresh } from './overview.js';
import { mailboxInput, importMailbox } from './mailbox/fields.js';

// Only locally generated passwords belong in this map, never pasted credentials.
let generatedPasswords = new Map();
function showGeneratedPasswords(download = false) {
  const rows = Array.from($('import-emails').options, ({ value: email }) =>
    `${email}\t${generatedPasswords.get(email.toLowerCase())}`);
  const text = rows.join('\n');
  $('import-passwords-text').value = text;
  const link = $('import-passwords-download');
  link.download = `capy-passwords-${Date.now()}.txt`;
  link.href = URL.createObjectURL(new Blob([text], { type: 'text/plain;charset=utf-8' }));
  $('import-passwords-status').textContent = `共 ${rows.length} 个密码。${download ? '若下载未开始，请点击下方「下载 TXT」。' : ''}`;
  $('import-passwords-dialog').showModal();
  if (download) link.click();
}
$('import-passwords-view').addEventListener('click', () => showGeneratedPasswords());
$('import-passwords-dialog').addEventListener('close', () => {
  $('import-passwords-text').value = '';
  const link = $('import-passwords-download');
  URL.revokeObjectURL(link.href);
  link.removeAttribute('href');
});

function parseSignupEmails(source) {
  let rows;
  if (source.trimStart().startsWith('[')) {
    try { rows = JSON.parse(source); }
    catch { throw new Error('请检查 JSON 数组格式'); }
  } else {
    const records = [];
    for (const line of source.split(/\r?\n/).filter(item => item.trim())) {
      const trimmed = line.trim();
      const previous = records.at(-1);
      const previousColumns = previous
        ? (previous.includes('\t') ? previous.split('\t') : previous.split('----')).length
        : 0;
      // A long field (for example an Outlook Refresh Token) may arrive wrapped
      // across lines. Join such continuation lines before splitting records.
      if (previous && previousColumns >= 4 && !/----|\t/.test(trimmed) && !validSignupEmail(trimmed)) {
        records[records.length - 1] = previous + trimmed;
      } else {
        records.push(line);
      }
    }
    rows = records.map(line => line.split(/----|\t/, 1)[0]);
  }
  if (!rows.length || rows.length > 100) throw new Error('请填写 1 至 100 个邮箱');
  const seen = new Set(state.accounts.map(account => account.email?.toLowerCase()));
  const emails = [];
  for (const [index, row] of rows.entries()) {
    const value = typeof row === 'string' ? row : row?.email;
    const email = typeof value === 'string' ? value.trim() : '';
    if (!validSignupEmail(email)) {
      throw new Error(`第 ${index + 1} 项邮箱格式不正确`);
    }
    const key = email.toLowerCase();
    if (seen.has(key)) continue;
    seen.add(key);
    emails.push(email);
  }
  return { emails, skipped: rows.length - emails.length, count: rows.length };
}

const signinPlaceholder = $('import-source').placeholder;
const importModeKey = 'capy-admin-import-mode';
function defaultImportMode() {
  try {
    const mode = localStorage.getItem(importModeKey);
    if (mode === 'signin' || mode === 'signup') return mode;
  } catch { /* The browser may have disabled local storage. */ }
  return '';
}
$('import-default').addEventListener('change', () => {
  try {
    if ($('import-default').checked) localStorage.setItem(importModeKey, $('import-mode').value);
    else localStorage.removeItem(importModeKey);
    $('import-error').textContent = '';
  } catch {
    $('import-default').checked = defaultImportMode() === $('import-mode').value;
    $('import-error').textContent = '浏览器无法保存默认导入模式，本次仍可正常导入。';
  }
});

function updateImportMode() {
  const signup = $('import-mode').value === 'signup';
  const preview = signup && $('import-emails').length > 0;
  $('import-mode-options').hidden = $('import-mode-options').disabled = preview;
  $('import-default').checked = defaultImportMode() === $('import-mode').value;
  $('import-back').hidden = !preview;
  $('import-cancel').hidden = preview;
  $('import-signin-help').hidden = signup;
  $('import-signup-help').hidden = !signup || preview;
  $('import-signin').hidden = $('import-signin').disabled = signup;
  $('import-signup').hidden = $('import-signup').disabled = !signup;
  $('import-preview').hidden = !preview;
  $('import-password-options').hidden = $('import-password').readOnly = preview;
  $('import-passwords-view').hidden = !preview || !generatedPasswords.size;
  $('import-directory-label').hidden = !signup || preview || $('import-directory').length < 2;
  $('import-source-label').hidden = $('import-source').disabled = preview;
  $('import-source').placeholder = signup ? 'friend@example.com\nfriend@outlook.com' : signinPlaceholder;
  $('import-submit').textContent = preview ? '开始注册并登录' : '立即导入';
  $('import-error').textContent = '';
}

function clearImportData() {
  generatedPasswords.clear();
  $('import-source').value = '';
  $('import-password').value = '';
  $('import-emails').replaceChildren();
  $('import-summary').textContent = '';
}

function previewSignup() {
  const password = $('import-password').value;
  if (password && !password.trim()) throw new Error('默认密码不能只包含空格');
  const { emails, skipped } = parseSignupEmails($('import-source').value);
  // Discard all original columns, including any mailbox credentials.
  $('import-source').value = '';
  if (!emails.length) {
    generatedPasswords.clear();
    throw new Error('所有邮箱均已在号池中，无需注册');
  }
  // Preserve previously exported passwords for addresses retained after editing.
  generatedPasswords = password ? new Map() : new Map(emails.map(email => {
    const key = email.toLowerCase();
    return [key, generatedPasswords.get(key) ?? randomSignupPassword()];
  }));
  const list = $('import-emails');
  list.replaceChildren(...emails.map(email => new Option(email, email)));
  list.selectedIndex = 0;
  $('import-summary').textContent = `待注册 ${emails.length} 个，跳过重复或已有邮箱 ${skipped} 个`;
  updateImportMode();
  list.focus();
  if (generatedPasswords.size) showGeneratedPasswords(true);
}

function removeSubmittedEmail(email) {
  const list = $('import-emails');
  if (list.value !== email) return;
  generatedPasswords.delete(email.toLowerCase());
  list.remove(list.selectedIndex);
  if (!list.length) {
    $('import-dialog').close();
    return;
  }
  list.selectedIndex = 0;
  $('import-summary').textContent = `剩余 ${list.length} 个邮箱待注册`;
}
$('import-back').addEventListener('click', () => {
  const list = $('import-emails');
  $('import-source').value = Array.from(list.options, option => option.value).join('\n');
  list.replaceChildren();
  updateImportMode();
  $('import-source').focus();
});
$('import-directory').addEventListener('change', ({ target }) => {
  const email = target.value;
  target.value = '';
  if (!email) return;
  const source = $('import-source');
  try {
    const text = source.value.trim();
    const { emails, count } = text ? parseSignupEmails(text) : { emails: [], count: 0 };
    if (!emails.some(item => item.toLowerCase() === email.toLowerCase())) {
      if (count >= 100) throw new Error('最多可添加 100 个邮箱');
      source.value = text.startsWith('[') ? JSON.stringify([...JSON.parse(text), email]) : [text, email].filter(Boolean).join('\n');
    }
    $('import-error').textContent = '';
  } catch (error) { $('import-error').textContent = error.message; }
});
$('import-mode').addEventListener('change', () => {
  if ($('import-mode').value === 'signin') clearImportData();
  updateImportMode();
});
$('import-button').addEventListener('click', () => {
  fillAddressPicker($('import-directory'));
  $('import-form').reset();
  $('import-mode').value = defaultImportMode() || 'signin';
  updateImportMode();
  $('import-dialog').showModal();
});
$('import-dialog').addEventListener('close', () => {
  $('import-directory').replaceChildren();
  clearImportData();
});
function setImportBusy(busy) {
  for (const id of ['import-button', 'import-fields', 'import-back', 'import-submit']) {
    $(id).disabled = busy;
  }
}
$('import-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  if ($('import-submit').disabled) return;
  $('import-error').textContent = '';
  try {
    const signup = $('import-mode').value === 'signup';
    if (signup && $('import-preview').hidden) return previewSignup();
    setImportBusy(true);
    if (signup) {
      const email = $('import-emails').value;
      if (!email) throw new Error('请选择一个邮箱');
      const signupPassword = generatedPasswords.get(email.toLowerCase()) ?? $('import-password').value;
      if (!signupPassword) throw new Error('请返回并重新生成注册密码');
      const job = await api('/account-login', { email, signupPassword });
      if ($('import-dialog').open) {
        removeSubmittedEmail(email);
        continueJob(job);
      }
      refresh();
      return;
    }
    const result = await api('/account-import', { source: $('import-source').value, mailbox: mailboxInput(importMailbox) });
    $('import-dialog').close();
    const imported = result.jobs?.length || 0;
    const skipped = result.duplicates?.length || 0;
    const summary = skipped ? `已导入 ${imported} 个账号，跳过 ${skipped} 个重复账号` : `已导入 ${imported} 个账号，登录将在后台进行`;
    toast(summary);
    await refresh();
  } catch (error) { $('import-error').textContent = error.message; }
  finally { setImportBusy(false); }
});
