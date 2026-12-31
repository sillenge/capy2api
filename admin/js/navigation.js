import { refreshGateway } from './gateway.js';
import { developerTabs, state } from './state.js';
import { clearBrowserAccount } from './registration-account.js';
import { $, toast } from './ui.js';
import { resetMailboxTest, prepareMailboxForm, changeMailView, refreshSelectedMailbox } from './mailbox/workspace.js';
import { inbox } from './mailbox/profiles.js';
import { syncBrowserTest, stopBrowserWatch } from './registration.js';
import { refresh } from './overview.js';
import { api } from './api.js';

const titles = {
  home: ['仪表盘', '查看 Capy2api 网关本次运行的请求、账号与连接状态。', ''],
  metrics: ['运行指标', '网关全局数据，包含直连账号与分组账号。每 5 秒更新。', ''],
  models: ['模型策略', '查看免费模型并设置网关的全局模型访问范围。', ''],
  logs: ['运行日志', '按频道查看本次运行的日志。', ''],
  archive: ['请求归档', '查询本机 JSONL 归档，仅保存请求元数据。', ''],
  accounts: ['账号管理', '添加并管理你代为托管的 Capy 账号。', '添加账号'],
  settings: ['系统设置', '管理账号心跳和开发者工具。保存后对所有管理员生效。', ''],
  'mail-index': ['邮箱管理', '按实际收信邮箱查看和整理最近收到的邮件。', ''],
  registration: ['注册测试', '官网注册测试只点击一次 Continue。本地演示不连接官网。', ''],
  keys: ['访问密钥', '生成密钥，将连接信息发给朋友。', '生成密钥'],
  proxies: ['IP 代理池', '配置上游请求使用的 HTTP(S) / SOCKS5 出口代理。', '添加代理'],
  usage: ['用量统计', '查看直连账号的上游余额和分组账号的本地请求记录。', ''],
};

export function configureGateway(enabled) {
  if (state.capy2api === enabled) return;
  state.capy2api = enabled;
  for (const el of document.querySelectorAll('[data-gateway]')) el.hidden = !enabled;
  $('test-all').hidden = !enabled;
  const filter = $('account-status-filter');
  for (const value of ['cold', 'dormant']) filter.querySelector(`[value="${value}"]`).hidden = enabled;
  filter.querySelector('[value="unhealthy"]').textContent = enabled ? '网关不可用' : '心跳异常';
  for (const id of ['min-warm', 'max-warm', 'min-cold', 'max-cold', 'cold-idle', 'heartbeat-interval']) {
    $(id).closest('.setting-row').hidden = enabled;
  }
  if (enabled) {
    titles.settings[1] = '管理登录、注册并发和开发者工具。账号由 Capy2api 调度，可在账号页手动测试心跳。';
    titles.proxies[1] = '代理池用于账号登录等管理任务，不改变 Capy2api 的对话出口。';
    titles.accounts = ['账号管理', '已有账号可直接登录，注册和批量导入的账号支持分组管理。', '添加账号'];
    titles.keys[1] = '按直连池、分组或指定账号发放密钥。点击限额可设置模型白名单。';
  }
}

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
  closeNav();
  if (changed) { $('page-error').hidden = true; window.scrollTo(0, 0); refreshGateway(true); }
  for (const name of Object.keys(titles)) {
    const panel = name === 'mail-index' ? 'mailbox' : name;
    $(`${panel}-panel`).hidden = name !== tab;
  }
  document.querySelector('.connection-bar').hidden = !['home', 'keys'].includes(tab);
  if (tab === 'registration') syncBrowserTest();
  else stopBrowserWatch();
  const [title, description, addLabel] = titles[tab];
  $('page-title').textContent = $('current-tab').textContent = title;
  $('managed-add').hidden = !state.capy2api || tab !== 'accounts';
  $('page-description').textContent = description;
  $('add-button').textContent = addLabel;
  $('add-button').hidden = !addLabel;
  $('import-button').hidden = tab !== 'accounts';
  $('browser-test-button').hidden = !state.browserTest || tab !== 'accounts';
  for (const button of document.querySelectorAll('[data-tab]')) button.classList.toggle('active', button.dataset.tab === tab);
  if (changed && mailboxPage) refreshSelectedMailbox();
}
$('registration-settings').addEventListener('click', () => {
  setTab('settings');
  $('developer-mode').focus();
});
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
  $('registration-hint').hidden = enabled;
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

const mobile = window.matchMedia('(max-width: 800px)');
function closeNav() {
  $('dashboard').classList.remove('nav-open');
  $('nav-shade').hidden = true;
  $('toggle-nav').setAttribute('aria-expanded', String(!mobile.matches && !$('dashboard').classList.contains('compact')));
}
$('toggle-nav').onclick = () => {
  if (!mobile.matches) {
    $('dashboard').classList.toggle('compact');
    closeNav();
  } else {
    $('dashboard').classList.add('nav-open');
    $('nav-shade').hidden = false;
    $('toggle-nav').setAttribute('aria-expanded', 'true');
  }
};
$('nav-shade').onclick = closeNav;
mobile.addEventListener('change', closeNav);
document.addEventListener('keydown', event => { if (event.key === 'Escape') closeNav(); });
for (const button of document.querySelectorAll('[data-go]')) button.onclick = () => setTab(button.dataset.go);
$('console-refresh').onclick = async () => {
  $('console-refresh').disabled = true;
  try {
    await refresh();
    if (['archive', 'models'].includes(state.tab)) await refreshGateway(true);
  } finally { $('console-refresh').disabled = false; }
};
