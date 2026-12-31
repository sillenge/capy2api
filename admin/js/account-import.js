import { accounts } from './inventory.js';
import { fillAddressPicker } from './mailbox/profiles.js';
import { $, toast } from './ui.js';
import { state } from './state.js';
import { validSignupEmail, randomSignupPassword } from './signup-fields.js';
import { api } from './api.js';
import { refresh } from './overview.js';
import { mailboxInput, importMailbox } from './mailbox/fields.js';
import { restoreInboxes } from './mailbox/workspace.js';

// Only locally generated passwords belong in this map, never pasted credentials.
let generatedPasswords = new Map();
// Mailbox columns from the pasted rows, reused by the mailbox management tab.
let signupMailboxes = new Map();
// The second column of a pasted row is the mailbox password. It becomes the
// default Capy registration password unless the shared default is filled in.
let mailboxPasswords = new Map();
const signupClientIdPattern = /^[\da-f]{8}-(?:[\da-f]{4}-){3}[\da-f]{12}$/i;

function parseSignupMailbox(line) {
  if (line.includes('----')) {
    const columns = line.split('----');
    if (columns.length !== 4) return null;
    const clientId = columns[2].trim();
    const refreshToken = columns[3].trim();
    if (!signupClientIdPattern.test(clientId) || !refreshToken || refreshToken.length > 16384) return null;
    return { provider: 'outlook', clientId, refreshToken };
  }
  const parts = line.split(/\s+-\s+/);
  if (parts.length < 2) return null;
  const provider = parts[1].trim().toLowerCase();
  if (!['outlook', 'icloud', 'gmail', 'qq', '163', '126'].includes(provider)) return null;
  const clientId = parts.length >= 3 ? parts[2].trim() : '';
  if (clientId && (provider !== 'outlook' || !signupClientIdPattern.test(clientId))) return null;
  return { provider, clientId };
}

function parseSignupMailboxPassword(line) {
  const columns = line.includes('----') ? line.split('----') : line.split('\t');
  if (columns.length !== 2 && columns.length !== 4) return '';
  const password = columns[1];
  if (!password || !password.trim() || password.length > 256 || /[\r\n\x00]/.test(password)) return '';
  return password;
}

function parseSignupMailboxObject(mailbox) {
  if (!mailbox || typeof mailbox !== 'object') return null;
  const provider = String(mailbox.provider ?? '').toLowerCase();
  const clientId = typeof mailbox.clientId === 'string' ? mailbox.clientId.trim() : '';
  const refreshToken = typeof mailbox.refreshToken === 'string' ? mailbox.refreshToken.trim() : '';
  if (!['outlook', 'icloud', 'gmail', 'qq', '163', '126'].includes(provider)) return null;
  if (clientId && (provider !== 'outlook' || !signupClientIdPattern.test(clientId))) return null;
  if (refreshToken && (!clientId || refreshToken.length > 16384)) return null;
  return { provider, clientId, ...(refreshToken ? { refreshToken } : {}) };
}
function showGeneratedPasswords(download = false) {
  // Never list mailbox passwords here: this dialog is only for generated ones.
  const rows = Array.from($('import-emails').options, ({ value: email }) =>
    `${email}\t${generatedPasswords.get(email.toLowerCase())}`)
    .filter(row => !row.endsWith('\tundefined'));
  const text = rows.join('\n');
  $('import-passwords-text').value = text;
  const link = $('import-passwords-download');
  link.download = `capy-passwords-${Date.now()}.txt`;
  link.href = URL.createObjectURL(new Blob([text], { type: 'text/plain;charset=utf-8' }));
  $('import-passwords-status').textContent = `共 ${rows.length} 个随机密码；使用邮箱密码或自己设置的地址不在列表中。${download ? '若下载未开始，请点击下方「下载 TXT」。' : ''}`;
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

function syncPasswordMode() {
  const mode = $('import-password-mode').value;
  $('import-custom-password').hidden = mode !== 'custom';
  $('import-password-hint').textContent = mode === 'custom'
    ? '本批邮箱共用填写的 Capy 注册密码，覆盖每行的邮箱密码，不生成也不导出密码。'
    : mode === 'random'
      ? '本批所有邮箱都生成独立的 16 位随机密码，在弹窗显示并下载明文 TXT 文件；不会使用每行第二列的邮箱密码。'
      : '优先使用每行第二列的邮箱密码作为 Capy 注册密码；没有邮箱密码的地址会生成独立的 16 位随机密码，随机密码在弹窗显示并下载明文 TXT 文件。不会提交每行第二列的邮箱密码。';
}
$('import-password-mode').addEventListener('change', syncPasswordMode);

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
    const parsed = [];
    for (const line of records) {
      const email = line.split(/----|\t/, 1)[0];
      const record = line.includes('\t') && !line.includes('----') ? line.split('\t').join('----') : line;
      parsed.push({ email, mailbox: parseSignupMailbox(record), password: parseSignupMailboxPassword(line) });
    }
    rows = parsed;
  }
  if (!rows.length || rows.length > 100) throw new Error('请填写 1 至 100 个邮箱');
  const seen = new Set(accounts().map(account => account.email?.toLowerCase()));
  const emails = [];
  const mailboxes = new Map();
  const passwords = new Map();
  for (const [index, row] of rows.entries()) {
    const value = typeof row === 'string' ? row : row?.email;
    const email = typeof value === 'string' ? value.trim() : '';
    if (!validSignupEmail(email)) {
      throw new Error(`第 ${index + 1} 项邮箱格式不正确`);
    }
    if (typeof row !== 'string') {
      const mailbox = parseSignupMailboxObject(row?.mailbox);
      if (mailbox) mailboxes.set(email.toLowerCase(), mailbox);
      const mailboxPassword = typeof row?.password === 'string' ? row.password
        : typeof row?.mailbox?.password === 'string' ? row.mailbox.password : '';
      if (mailboxPassword && mailboxPassword.trim() && mailboxPassword.length <= 256 &&
          !/[\r\n\x00]/.test(mailboxPassword)) {
        passwords.set(email.toLowerCase(), mailboxPassword);
      }
    }
    const key = email.toLowerCase();
    if (seen.has(key)) continue;
    seen.add(key);
    emails.push(email);
  }
  return { emails, mailboxes, passwords, skipped: rows.length - emails.length, count: rows.length };
}

const maxImportConcurrency = 16;
for (let threads = 1; threads <= maxImportConcurrency; threads += 1) {
  $('import-concurrency').add(new Option(`${threads} 个线程`, String(threads)));
}
let concurrencyMode = '';

// Each import mode keeps its own concurrency; changing modes loads that mode's
// saved value, while manual choices survive preview/back steps.
function syncConcurrency() {
  const mode = $('import-mode').value;
  if (concurrencyMode === mode) return;
  concurrencyMode = mode;
  const saved = mode === 'signup' ? state.settings.registrationConcurrency : state.settings.loginConcurrency;
  const value = Math.min(maxImportConcurrency, Math.max(1, Number(saved) || (mode === 'signup' ? 1 : 5)));
  $('import-concurrency').value = String(value);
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

function syncImportGroup() {
  const select = $('import-group');
  const previous = select.value;
  select.replaceChildren(...state.groups.map(group => new Option(group, group)));
  select.value = state.groups.includes(previous) ? previous : state.defaultGroup;
}

function updateImportMode() {
  syncConcurrency();
  syncImportGroup();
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
  $('import-password-options').hidden = preview;
  $('import-password-mode').disabled = preview;
  $('import-password').readOnly = preview;
  syncPasswordMode();
  $('import-passwords-view').hidden = !preview || !generatedPasswords.size;
  $('import-directory-label').hidden = !signup || preview || $('import-directory').length < 2;
  $('import-source-label').hidden = $('import-source').disabled = preview;
  $('import-source').placeholder = signup ? 'friend@example.com\nfriend@outlook.com' : signinPlaceholder;
  $('import-submit').textContent = preview ? '开始注册并登录' : '立即导入';
  const browser = state.browserConfigured === true;
  $('import-register-mode-options').hidden = !signup || !browser;
  $('import-register-window').disabled = !state.browserWindow;
  if (!browser || !state.browserWindow) $('import-register-mode').value = 'cli';
  $('import-register-mode-hint').textContent = state.browserWindow
    ? '使用 Ant Browser 完成官网注册、验证码和工作区引导，成功后自动登录并加入号池。命令行模式无头运行并输出日志；可视化窗口在服务主机桌面显示。'
    : '使用 Ant Browser 完成官网注册、验证码和工作区引导，成功后自动登录并加入号池。未检测到图形桌面，仅可使用命令行模式。';
  $('import-error').textContent = '';
}

function clearImportData() {
  generatedPasswords.clear();
  signupMailboxes.clear();
  mailboxPasswords.clear();
  $('import-source').value = '';
  $('import-password').value = '';
  $('import-password-mode').value = 'email';
  syncPasswordMode();
  $('import-emails').replaceChildren();
  $('import-summary').textContent = '';
}

function previewSignup() {
  const mode = $('import-password-mode').value;
  const password = mode === 'custom' ? $('import-password').value : '';
  if (mode === 'custom' && !password.trim()) throw new Error('请填写 Capy 注册密码');
  const { emails, mailboxes, passwords, skipped } = parseSignupEmails($('import-source').value);
  // Discard all original columns, including any mailbox credentials.
  $('import-source').value = '';
  if (!emails.length) {
    generatedPasswords.clear();
    throw new Error('所有邮箱均已在号池中，无需注册');
  }
  // Preserve previously exported passwords and mailbox columns for retained
  // addresses, and reuse parsed mailbox information for later code fetching.
  const previousPasswords = generatedPasswords;
  const previousRowPasswords = mailboxPasswords;
  mailboxPasswords = new Map();
  for (const email of emails) {
    const key = email.toLowerCase();
    const rowPassword = passwords.get(key) ?? previousRowPasswords.get(key);
    if (rowPassword) mailboxPasswords.set(key, rowPassword);
  }
  const needsRandom = email => mode === 'random' ||
    (mode === 'email' && !mailboxPasswords.has(email.toLowerCase()));
  generatedPasswords = mode === 'custom' ? new Map() : new Map(emails
    .filter(needsRandom)
    .map(email => {
      const key = email.toLowerCase();
      return [key, previousPasswords.get(key) ?? randomSignupPassword()];
    }));
  const previousMailboxes = signupMailboxes;
  signupMailboxes = new Map();
  for (const email of emails) {
    const key = email.toLowerCase();
    const mailbox = mailboxes.get(key) ?? previousMailboxes.get(key);
    if (mailbox) signupMailboxes.set(key, mailbox);
  }
  const list = $('import-emails');
  list.replaceChildren(...emails.map(email => new Option(email, email)));
  list.selectedIndex = 0;
  const mailboxPasswordCount = mode === 'email'
    ? emails.filter(email => mailboxPasswords.has(email.toLowerCase())).length
    : 0;
  const mailboxPasswordInfo = mailboxPasswordCount ? `，其中 ${mailboxPasswordCount} 个使用邮箱密码` : '';
  $('import-summary').textContent = `待注册 ${emails.length} 个${mailboxPasswordInfo}，跳过重复或已有邮箱 ${skipped} 个`;
  updateImportMode();
  list.focus();
  if (generatedPasswords.size) showGeneratedPasswords(true);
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
  concurrencyMode = '';
  updateImportMode();
  $('import-dialog').showModal();
});
$('import-dialog').addEventListener('close', () => {
  if ($('import-dialog').open) return;
  $('import-directory').replaceChildren();
  clearImportData();
  updateImportMode();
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
      const passwordMode = $('import-password-mode').value;
      const defaultPassword = passwordMode === 'custom' ? $('import-password').value : '';
      const accounts = Array.from($('import-emails').options, ({ value: email }) => {
        const key = email.toLowerCase();
        const mailbox = signupMailboxes.get(key);
        return {
          email,
          signupPassword: passwordMode === 'custom'
            ? defaultPassword
            : passwordMode === 'email'
              ? mailboxPasswords.get(key) || generatedPasswords.get(key) || ''
              : generatedPasswords.get(key) || '',
          ...(mailbox ? { mailbox } : {}),
        };
      });
      if (!accounts.length) throw new Error('请返回并重新生成注册密码');
      if (accounts.some(item => !item.signupPassword)) throw new Error('请返回并重新生成注册密码');
      const mode = state.browserConfigured === true ? $('import-register-mode').value : '';
      const concurrency = Number($('import-concurrency').value) || undefined;
      const result = await api('/account-import-signup', { mode, accounts, concurrency, group: $('import-group').value });
      const queued = result.jobs?.length || 0;
      const skipped = result.duplicates?.length || 0;
      clearImportData();
      updateImportMode();
      $('import-dialog').close();
      toast(skipped ? `已加入注册队列 ${queued} 个，跳过 ${skipped} 个重复账号` : `已加入注册队列 ${queued} 个，注册将在后台进行`);
      await Promise.all([refresh(), restoreInboxes()]);
      return;
    }
    const concurrency = Number($('import-concurrency').value) || undefined;
    const result = await api('/account-import', {
      source: $('import-source').value, mailbox: mailboxInput(importMailbox), concurrency,
      group: $('import-group').value,
    });
    $('import-dialog').close();
    const imported = result.jobs?.length || 0;
    const skipped = result.duplicates?.length || 0;
    const summary = skipped ? `已导入 ${imported} 个账号，跳过 ${skipped} 个重复账号` : `已导入 ${imported} 个账号，登录将在后台进行`;
    toast(summary);
    // Batch-imported mailboxes are reused by the mailbox management tab.
    await Promise.all([refresh(), restoreInboxes()]);
  } catch (error) { $('import-error').textContent = error.message; }
  finally { setImportBusy(false); }
});
