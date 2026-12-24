import { developerTabs, state } from './state.js';
import { clearBrowserAccount } from './registration-account.js';
import { $, toast } from './ui.js';
import { resetMailboxTest, prepareMailboxForm, changeMailView, refreshSelectedMailbox } from './mailbox/workspace.js';
import { inbox } from './mailbox/profiles.js';
import { syncBrowserTest, stopBrowserWatch } from './registration.js';
import { refresh } from './overview.js';
import { api } from './api.js';

const titles = {
  accounts: ['账号', '添加并管理你代为托管的 Capy 账号。', '添加账号'],
  settings: ['设置', '管理账号心跳和开发者工具。保存后对所有管理员生效。', ''],
  'mail-index': ['邮箱管理', '按实际收信邮箱查看和整理最近收到的邮件。', ''],
  registration: ['注册测试', '官网注册测试只点击一次 Continue。本地演示不连接官网。', ''],
  keys: ['访问密钥', '生成密钥，将连接信息发给朋友。', '生成密钥'],
  proxies: ['IP 代理池', '配置上游请求使用的 HTTP(S) / SOCKS5 出口代理。', '添加代理'],
  usage: ['使用情况', '查看号池与 IP 代理健康度，以及请求与 token 统计。', ''],
};

export function setTab(tab) {
  if (developerTabs.includes(tab) && !state.settings.developerMode) return;
  const mailboxPage = tab === 'mail-index';
  const changed = state.tab !== tab;
  if (changed) {
    if (state.tab === 'registration') clearBrowserAccount();
    if (tab === 'settings') resetSettingsForm();
    if (!$('mailbox-panel').hidden) {
      resetMailboxTest();
    }
    if (mailboxPage) prepareMailboxForm('inbox');
  }
  state.tab = tab;
  for (const name of Object.keys(titles)) {
    const panel = name === 'mail-index' ? 'mailbox' : name;
    $(`${panel}-panel`).hidden = name !== tab;
  }
  document.querySelector('.connection-bar').hidden = mailboxPage || tab === 'registration' || tab === 'settings';
  if (tab === 'registration') syncBrowserTest();
  else stopBrowserWatch();
  const [title, description, addLabel] = titles[tab];
  $('page-title').textContent = title;
  $('page-description').textContent = description;
  $('add-button').textContent = addLabel;
  $('add-button').hidden = !addLabel;
  $('import-button').hidden = tab !== 'accounts';
  $('browser-test-button').hidden = !state.browserTest || tab !== 'accounts';
  for (const button of document.querySelectorAll('[data-tab]')) button.classList.toggle('active', button.dataset.tab === tab);
  if (changed && mailboxPage) refreshSelectedMailbox();
}
$('browser-test-button').addEventListener('click', () => setTab('registration'));
for (const button of document.querySelectorAll('[data-tab]')) {
  button.addEventListener('click', () => {
    setTab(button.dataset.tab);
    if (button.dataset.tab === 'usage') refresh();
  });
}
$('browser-account-manage').addEventListener('click', () => setTab('mail-index'));
let settingsDirty = false;

function resetSettingsForm() {
  $('min-cold').value = state.settings.minColdAccounts ?? 2;
  $('max-cold').value = state.settings.maxColdAccounts ?? 10;
  $('cold-idle').value = state.settings.coldIdleMinutes ?? 30;
  $('min-warm').value = state.settings.minWarmAccounts ?? 10;
  $('max-warm').value = state.settings.maxWarmAccounts ?? 30;
  $('heartbeat-interval').value = state.settings.heartbeatIntervalSeconds;
  $('login-concurrency').value = state.settings.loginConcurrency ?? 5;
  $('registration-concurrency').value = state.settings.registrationConcurrency ?? 1;
  $('developer-mode').checked = state.settings.developerMode;
  $('settings-error').textContent = '';
  settingsDirty = false;
}

export function applySettings(settings) {
  const enabled = settings.developerMode === true;
  state.settings = settings;
  state.browserTest = enabled && state.browserConfigured;
  for (const tab of developerTabs) document.querySelector(`[data-tab="${tab}"]`).hidden = !enabled;
  $('mailbox-test-button').hidden = !enabled;
  $('browser-test-button').hidden = !state.browserTest || state.tab !== 'accounts';
  $('test-account-mailbox').hidden = !enabled || $('mailbox-fields').hidden;
  if (!enabled) {
    if (developerTabs.includes(state.tab)) setTab('accounts');
    if (state.tab === 'mail-index' && inbox.view === 'test') changeMailView('inbox');
    if ($('mailbox-test-dialog').open) $('mailbox-test-dialog').close();
  }
  if (state.tab === 'settings' && !settingsDirty) resetSettingsForm();
}
$('settings-form').addEventListener('input', () => { settingsDirty = true; });
$('settings-reset').addEventListener('click', resetSettingsForm);
$('settings-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  if ($('settings-submit').disabled) return;
  const minColdAccounts = Number($('min-cold').value);
  const maxColdAccounts = Number($('max-cold').value);
  const coldIdleMinutes = Number($('cold-idle').value);
  if (minColdAccounts >= maxColdAccounts) {
    $('settings-error').textContent = '冷池补充下限必须小于上限';
    return;
  }
  const minWarmAccounts = Number($('min-warm').value);
  const maxWarmAccounts = Number($('max-warm').value);
  if (minWarmAccounts > maxWarmAccounts) {
    $('settings-error').textContent = '热池下限不能超过上限';
    return;
  }
  $('settings-fields').disabled = $('settings-reset').disabled = $('settings-submit').disabled = true;
  $('settings-error').textContent = '';
  try {
    const settings = await api('/settings', {
      minWarmAccounts, maxWarmAccounts, minColdAccounts, maxColdAccounts, coldIdleMinutes,
      heartbeatIntervalSeconds: Number($('heartbeat-interval').value),
      developerMode: $('developer-mode').checked,
      loginConcurrency: Number($('login-concurrency').value),
      registrationConcurrency: Number($('registration-concurrency').value),
    });
    settingsDirty = false;
    applySettings(settings);
    toast('设置已保存');
  } catch (error) { $('settings-error').textContent = error.message; }
  finally { $('settings-fields').disabled = $('settings-reset').disabled = $('settings-submit').disabled = false; }
});
