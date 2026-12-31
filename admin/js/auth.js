import { stopBrowserWatch } from './registration.js';
import { $, showError } from './ui.js';
import { setTab, applySettings } from './navigation.js';
import { clearInboxes, restoreInboxes } from './mailbox/workspace.js';
import { resetBatches } from './batch.js';
import { stopRefresh, refresh } from './overview.js';
import { stopJobPoll, continueJob } from './account-editor.js';
import { state, defaultSettings } from './state.js';
import { api } from './api.js';
import { terminalJobStates } from './job-progress.js';

let setupToken = new URLSearchParams(location.hash.slice(1)).get('setup') || '';
if (location.hash) history.replaceState(null, '', location.pathname);
export function showAuth(setup) {
  stopBrowserWatch();
  $('browser-test-error').textContent = '';
  setTab('accounts');
  applySettings(defaultSettings);
  clearInboxes();
  resetBatches();
  stopRefresh();
  stopJobPoll();
  state.csrf = '';
  state.native = { accounts: [], keys: [] };
  $('log-lines').textContent = '';
  $('billing-body').replaceChildren();
  state.job = null;
  $('dashboard').hidden = true;
  $('auth').hidden = false;
  for (const dialog of document.querySelectorAll('dialog[open]')) dialog.close();
  state.setup = setup;
  $('auth-title').textContent = setup ? '设置管理员密码' : '管理员登录';
  $('auth-description').textContent = setup ? '设置后即可添加账号和生成访问密钥。' : '登录后管理账号和访问密钥。';
  $('auth-submit').textContent = setup ? '设置密码并进入' : '登录';
  $('password').autocomplete = setup ? 'new-password' : 'current-password';
  $('password').minLength = setup ? 10 : 1;
  $('setup-token-label').hidden = !setup || Boolean(setupToken);
  $('setup-token').required = setup && !setupToken;
  $('auth-error').textContent = '';
  $('password').value = '';
  $('remember-login').checked = false;
  $('password').focus();
}

export async function enter(session) {
  state.csrf = session.csrf;
  setupToken = '';
  $('setup-token').value = '';
  $('password').value = '';
  $('auth').hidden = true;
  $('dashboard').hidden = false;
  await Promise.all([refresh(), restoreInboxes()]);
  if (state.capy2api && state.csrf) setTab('home');
  const pending = sessionStorage.getItem('capy-login-job');
  if (pending) {
    try {
      const job = await api(`/jobs/${pending}`);
      if (!terminalJobStates.includes(job.state)) {
        continueJob(job);
      } else sessionStorage.removeItem('capy-login-job');
    } catch { sessionStorage.removeItem('capy-login-job'); }
  }
}
$('auth-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  $('auth-submit').disabled = true;
  $('auth-error').textContent = '';
  try {
    const result = await api(state.setup ? '/setup' : '/login', {
      password: $('password').value, token: setupToken || $('setup-token').value.trim(),
      remember: $('remember-login').checked,
    });
    await enter(result);
  } catch (error) { $('auth-error').textContent = error.message; }
  finally { $('auth-submit').disabled = false; }
});
$('logout').addEventListener('click', async () => {
  try {
    await api('/logout', {});
    showAuth(false);
  } catch (error) { showError(error.message); }
});
