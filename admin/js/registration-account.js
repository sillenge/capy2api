import { state } from './state.js';
import { mailIndexes } from './mailbox/profiles.js';
import { validSignupEmail, randomSignupPassword } from './signup-fields.js';
import { $ } from './ui.js';

// Connection state controls visibility; registration eligibility is a separate check.
function connectedMailboxes() {
  const accounts = new Set(state.accounts.filter(account => !account.signupPlaceholder).map(account => account.email?.toLowerCase()));
  const boxes = new Map();
  for (const { user, inboxId, failure } of mailIndexes.values()) {
    if (!inboxId || failure) continue;
    const key = user.toLowerCase();
    if (boxes.has(key)) continue;
    const reason = accounts.has(key) ? '已在号池中'
      : validSignupEmail(user) ? '' : '邮箱格式不符合注册要求';
    boxes.set(key, { user, reason });
  }
  return [...boxes.values()];
}

export function browserMailboxEmails() {
  return connectedMailboxes().filter(box => !box.reason).map(box => box.user);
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
  const boxes = connectedMailboxes();
  const selected = source.value;
  const ready = $('browser-account-password').readOnly;
  // Preserve the open dropdown during periodic overview refreshes.
  if (source.length !== boxes.length + 1 || boxes.some(({ user, reason }, i) => {
    const option = source.options[i + 1];
    return option.value !== user || option.dataset.reason !== reason;
  })) {
    source.replaceChildren(new Option(boxes.length ? '请选择已连接的邮箱' : '暂无已连接邮箱，请先连接收件箱', ''),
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
$('browser-account').addEventListener('toggle', () => {
  if (!$('browser-account').open) clearBrowserAccount();
});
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
    if (!browserMailboxEmails().includes(source.value)) throw new Error('请选择已登录的测试邮箱');
    if (password.value && !password.value.trim()) throw new Error('注册密码不能只包含空格');
    if (!password.value) password.value = randomSignupPassword();
    $('browser-account-error').textContent = '';
    setBrowserAccountReady(true);
  } catch (error) { $('browser-account-error').textContent = error.message; }
});
