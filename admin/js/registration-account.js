import { accounts } from './inventory.js';
import { savedMailboxes } from './mailbox/profiles.js';
import { validSignupEmail, randomSignupPassword } from './signup-fields.js';
import { $ } from './ui.js';

// Registration can use every saved Outlook mailbox; no per-mailbox connection
// or authorization step is required.
function availableMailboxes() {
  const existing = new Set(accounts().filter(account => !account.signupPlaceholder).map(account => account.email?.toLowerCase()));
  const boxes = new Map();
  for (const { user, hasRefreshToken } of savedMailboxes.values()) {
    const key = user.toLowerCase();
    if (boxes.has(key)) continue;
    const reason = existing.has(key) ? '已在号池中'
      : !hasRefreshToken ? '未保存 Outlook 令牌'
      : validSignupEmail(user) ? '' : '邮箱格式不符合注册要求';
    boxes.set(key, { user, reason });
  }
  return [...boxes.values()];
}

export function browserMailboxEmails() {
  return availableMailboxes().filter(box => !box.reason).map(box => box.user);
}

function updateSelection() {
  const source = $('browser-account-source');
  const reason = source.selectedOptions[0]?.dataset.reason;
  $('browser-account-error').textContent = reason ? `该邮箱${reason}，请换一个邮箱。` : '';
  $('browser-account-add').disabled = source.length <= 1 || Boolean(reason);
}
$('browser-account-source').addEventListener('change', updateSelection);

export function syncBrowserMailboxes() {
  const source = $('browser-account-source');
  const boxes = availableMailboxes();
  const selected = source.value;
  const ready = $('browser-account-password').readOnly;
  // Preserve the open dropdown during periodic overview refreshes.
  if (source.length !== boxes.length + 1 || boxes.some(({ user, reason }, i) => {
    const option = source.options[i + 1];
    return option.value !== user || option.dataset.reason !== reason;
  })) {
    source.replaceChildren(new Option(boxes.length ? '请选择邮箱' : '暂无已保存令牌的 Outlook 邮箱', ''),
      ...boxes.map(({ user, reason }) => {
        const option = new Option(reason ? `${user}（${reason}）` : user, user);
        option.dataset.reason = reason;
        return option;
      }));
    const current = boxes.find(box => box.user === selected);
    if (selected && (!current || (ready && current.reason))) clearBrowserAccount();
    source.value = current?.user || '';
    setBrowserAccountReady($('browser-account-password').readOnly);
    updateSelection();
  } else {
    source.disabled = ready || !boxes.length;
  }
}

function setBrowserAccountReady(ready) {
  const source = $('browser-account-source');
  const empty = source.length <= 1;
  $('browser-signup-submit').disabled = !ready;
  source.disabled = ready || empty;
  $('browser-account-add').disabled = empty;
  $('browser-account-password').disabled = empty;
  $('browser-account-show').disabled = empty;
  $('browser-account-password').readOnly = ready;
  $('browser-account-add').hidden = ready;
  $('browser-account-clear').hidden = !ready;
  $('browser-account-ready').hidden = !ready;
}

export function clearBrowserAccount() {
  $('browser-account-form').reset();
  $('browser-account-password').type = 'password';
  $('browser-account-error').textContent = '';
  setBrowserAccountReady(false);
}
window.addEventListener('pagehide', () => { clearBrowserAccount(); $('browser-code').value = ''; });
$('browser-account-clear').addEventListener('click', clearBrowserAccount);
$('browser-account-show').addEventListener('change', event => {
  $('browser-account-password').type = event.target.checked ? 'text' : 'password';
});
$('browser-account-form').addEventListener('submit', event => {
  event.preventDefault();
  const source = $('browser-account-source');
  const password = $('browser-account-password');
  if (source.disabled) return;
  try {
    if (!browserMailboxEmails().includes(source.value)) throw new Error('请选择已保存 Outlook 令牌的测试邮箱');
    if (password.value && !password.value.trim()) throw new Error('注册密码不能只包含空格');
    if (!password.value) password.value = randomSignupPassword();
    $('browser-account-error').textContent = '';
    setBrowserAccountReady(true);
  } catch (error) { $('browser-account-error').textContent = error.message; }
});
