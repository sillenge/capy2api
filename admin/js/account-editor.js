import { fillAddressPicker } from './mailbox/profiles.js';
import { $, toast, showError } from './ui.js';
import { state } from './state.js';
import { updateMailbox, updateMailboxProvider, clearMailboxSecrets, mailboxInput, accountMailbox } from './mailbox/fields.js';
import { setTab } from './navigation.js';
import { renderMailScan, renderLoginTimeline, jobProgressText } from './job-progress.js';
import { refresh } from './overview.js';
import { api } from './api.js';

let pollTimer;
function clearSignupPassword() {
  $('signup-password').value = '';
  $('signup-show').checked = false;
  $('signup-password').type = 'password';
}
function clearLoginPassword() {
  $('login-password').value = '';
  $('login-show').checked = false;
  $('login-password').type = 'password';
}

function reloginSavedPassword() {
  return state.relogin ? state.accounts.find(account => account.id === state.relogin)?.passwordSaved === true : false;
}

function updateMethod() {
  const intent = $('account-intent').value;
  const email = intent !== 'cookie';
  const signup = intent === 'signup';
  const signin = intent === 'signin';
  const savedPassword = signin && reloginSavedPassword();
  const method = $('login-method').value;
  $('account-directory-label').hidden = !signup || Boolean(state.relogin) || $('account-directory').length < 2;
  $('email-label').hidden = !email;
  $('account-email').required = email;
  $('account-email').readOnly = signup && Boolean(state.relogin);
  $('login-method-label').hidden = !signup;
  $('account-group-label').hidden = Boolean(state.relogin);
  $('signup-password-label').hidden = !signup;
  $('signup-show-label').hidden = !signup;
  $('signup-password-hint').hidden = !signup;
  $('signup-password').required = signup;
  if (!signup) clearSignupPassword();
  $('login-password-label').hidden = !signin;
  $('login-show-label').hidden = !signin;
  $('login-password-hint').hidden = !signin;
  $('login-password').required = signin && !savedPassword;
  $('login-password').placeholder = savedPassword ? '已保存旧密码，留空使用' : '';
  $('login-password-hint').textContent = savedPassword
    ? '此账号已保存旧密码，留空将使用旧密码登录；填写新密码时会改用新密码，并在成功后覆盖保存。'
    : '使用已有 Capy 账号的密码登录，登录成功后密码会加密保存在本地，不会显示在任务记录或日志中。';
  if (!signin) clearLoginPassword();
  $('cookie-label').hidden = email;
  $('account-cookie').required = !email;
  $('mailbox-fields').hidden = !signup || method !== 'mailbox';
  $('test-account-mailbox').hidden = !state.settings.developerMode || $('mailbox-fields').hidden;
  $('account-submit').textContent = signup ? '开始注册' : intent === 'signin' ? '登录并导入' : '立即导入';
  updateMailbox();
}

export function continueJob(job) {
  if (job.browserSignup) return setTab('registration');
  openAccount(job.accountId);
  if (job.signup) $('account-title').textContent = '注册并登录';
  $('account-name').value = job.name;
  $('account-email').value = job.email;
  $('account-intent').value = job.signup ? 'signup' : job.method === 'cookie' ? 'cookie' : 'signin';
  if (job.signup && (job.method === 'mailbox' || job.method === 'email')) $('login-method').value = job.method;
  updateMethod();
  state.job = job.id;
  sessionStorage.setItem('capy-login-job', job.id);
  renderJob(job);
}

export function openAccount(id = null) {
  $('account-form').reset();
  if (!id) fillAddressPicker($('account-directory'));
  state.relogin = id;
  const account = state.accounts.find((a) => a.id === id);
  $('account-title').textContent = id ? '重新登录账号' : '添加账号';
  $('account-name-label').hidden = Boolean(id);
  $('account-name').value = account?.name || '';
  $('account-email').value = account?.email || '';
  const groupPicker = $('account-group');
  groupPicker.replaceChildren(...state.groups.map(group => new Option(group, group)));
  groupPicker.value = account?.group || state.defaultGroup;
  updateMailboxProvider();
  if (id) $('account-intent').value = 'signin';
  $('account-fields').hidden = false;
  $('account-error').textContent = '';
  $('login-progress').textContent = '';
  $('login-progress-panel').hidden = true;
  $('login-timeline-details').open = false;
  renderMailScan($('login-mail-scan'));
  renderLoginTimeline($('login-timeline'), []);
  $('code-label').hidden = true;
  $('login-code').required = false;
  renderSignupProfile([]);
  renderLoginQR();
  $('account-submit').disabled = false;
  updateMethod();
  $('account-dialog').showModal();
}

function renderSignupProfile(fields) {
  const container = $('signup-profile');
  container.hidden = fields.length === 0;
  for (const input of container.querySelectorAll('[data-profile]')) {
    const shown = fields.includes(input.dataset.profile);
    input.closest('label').hidden = !shown;
    input.required = shown;
    if (!shown) input.value = '';
  }
  if (!container.hidden && !container.contains(document.activeElement)) container.querySelector('[data-profile]:required')?.focus();
}

function renderLoginQR(job) {
  const show = job?.state === 'code' && job.prompt.hasQr;
  $('login-qr-panel').hidden = !show;
  const image = $('login-qr');
  if (show) {
    const source = `/admin/api/jobs/${job.id}/qr`;
    if (image.getAttribute('src') !== source) image.src = source;
  } else image.removeAttribute('src');
}

function renderJob(job) {
  clearTimeout(pollTimer);
  $('login-progress-panel').hidden = false;
  $('login-progress').textContent = jobProgressText(job);
  renderMailScan($('login-mail-scan'), job.mailScan);
  if (job.history) renderLoginTimeline($('login-timeline'), job.history);
  $('account-fields').hidden = true;
  for (const field of $('account-fields').querySelectorAll('input, textarea, select')) field.required = false;
  $('code-label').hidden = job.state !== 'code';
  $('login-code').required = job.state === 'code';
  renderLoginQR(job);
  renderSignupProfile(job.state === 'profile' ? job.prompt.fields : []);
  $('account-submit').disabled = !['code', 'profile'].includes(job.state);
  $('account-submit').textContent = job.state === 'profile' ? '提交注册资料' : job.state === 'code' ? '验证并继续' : '正在处理…';
  if (job.state === 'code') {
    const names = { email_code: '邮箱验证码', phone_code: '短信验证码', totp: '验证器动态码', backup_code: '备用恢复码' };
    $('code-title').textContent = `${job.signup ? '注册 · ' : job.prompt.second ? '二次验证 · ' : ''}${names[job.prompt.strategy] || '验证码'}`;
    if (job.prompt.destination && job.prompt.strategy === 'email_code' && !job.prompt.error) $('login-progress').textContent += ` · 请查收 ${job.prompt.destination}`;
    if (document.activeElement !== $('login-code')) $('login-code').focus();
  }
  if (job.state === 'complete') {
    state.job = null;
    sessionStorage.removeItem('capy-login-job');
    $('account-dialog').close();
    toast(job.message);
    refresh();
    return;
  }
  if (['failed', 'cancelled'].includes(job.state)) {
    state.job = null;
    sessionStorage.removeItem('capy-login-job');
    $('account-error').textContent = job.message;
    if (job.signup) {
      state.relogin = job.accountId;
      $('account-name-label').hidden = true;
    }
    $('account-fields').hidden = false;
    $('account-submit').disabled = false;
    updateMethod();
    return;
  }
  pollTimer = setTimeout(async () => {
    const id = job.id;
    try {
      const updated = await api(`/jobs/${id}`);
      if (state.job === id && $('account-dialog').open) renderJob(updated);
    } catch (error) {
      if (state.job !== id || !$('account-dialog').open) return;
      $('account-error').textContent = error.message;
      $('account-submit').disabled = true;
    }
  }, 800);
}

$('account-directory').addEventListener('change', ({ target }) => {
  if (!target.value) return;
  $('account-email').value = target.value;
  target.value = '';
  clearMailboxSecrets();
  $('login-method').value = 'email';
  updateMethod();
  updateMailboxProvider();
});
$('empty-add-account').addEventListener('click', () => openAccount());
$('login-method').addEventListener('change', updateMethod);
$('account-intent').addEventListener('change', updateMethod);
$('signup-show').addEventListener('change', () => {
  $('signup-password').type = $('signup-show').checked ? 'text' : 'password';
});
$('login-show').addEventListener('change', () => {
  $('login-password').type = $('login-show').checked ? 'text' : 'password';
});
$('account-dialog').addEventListener('close', () => {
  $('account-directory').replaceChildren();
  clearTimeout(pollTimer);
  clearSignupPassword();
  clearLoginPassword();
  $('account-cookie').value = '';
  renderSignupProfile([]);
  renderLoginQR();
  clearMailboxSecrets();
  $('login-code').value = '';
  if (state.job) {
    const id = state.job;
    state.job = null;
    sessionStorage.removeItem('capy-login-job');
    api(`/jobs/${id}/cancel`, {}).catch((error) => showError(error.message));
  }
});
$('account-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  $('account-submit').disabled = true;
  $('account-error').textContent = '';
  try {
    let job;
    if (state.job) {
      if (!$('signup-profile').hidden) {
        const fields = Object.fromEntries([...$('signup-profile').querySelectorAll('[data-profile]:required')]
          .map((input) => [input.dataset.profile, input.value.trim()]));
        job = await api(`/jobs/${state.job}/profile`, { fields });
      } else {
        job = await api(`/jobs/${state.job}/code`, { code: $('login-code').value.trim() });
        $('login-code').value = '';
      }
    } else {
      const input = { name: $('account-name').value.trim(), accountId: state.relogin };
      const method = $('login-method').value;
      const intent = $('account-intent').value;
      if (!state.relogin) input.group = $('account-group').value;
      if (intent === 'cookie') input.cookie = $('account-cookie').value.trim();
      else {
        input.email = $('account-email').value.trim();
        if (intent === 'signup') {
          input.signupPassword = $('signup-password').value;
          if (method === 'mailbox') input.mailbox = mailboxInput(accountMailbox);
        } else {
          const password = $('login-password').value;
          if (password) input.password = password;
          else if (reloginSavedPassword()) input.useSavedPassword = true;
          else throw new Error('请填写 Capy 账号密码');
        }
      }
      job = await api('/account-login', input);
      clearMailboxSecrets();
      clearSignupPassword();
      clearLoginPassword();
      $('account-cookie').value = '';
      state.job = job.id;
      sessionStorage.setItem('capy-login-job', job.id);
      if (job.signup) {
        renderJob(job);
        refresh();
        return;
      }
      await refresh();
      // Account imports are non-blocking. If verification is needed, the task
      // remains in the login-task list and can be resumed from there.
      clearTimeout(pollTimer);
      state.job = null;
      sessionStorage.removeItem('capy-login-job');
      $('account-dialog').close();
      toast(job.state === 'code' ? '账号已导入，请在登录任务中填写验证码' : '账号已导入，登录将在后台进行');
      return;
    }
    renderJob(job);
  } catch (error) {
    $('account-error').textContent = error.message;
    $('account-submit').disabled = false;
  }
});

export function stopJobPoll() { clearTimeout(pollTimer); }
