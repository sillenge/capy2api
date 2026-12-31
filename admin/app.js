import { renderCounts, refreshGateway } from './js/gateway.js';
import { openDirect } from './js/inventory.js';
import './js/theme.js';
import './js/account-import.js';
import { $, toast, copy } from './js/ui.js';
import { apiBase, state } from './js/state.js';
import { openAccount } from './js/account-editor.js';
import { openKey, renderKeys } from './js/keys.js';
import { openProxy, renderProxies } from './js/proxies.js';
import { renderAccounts } from './js/accounts.js';
import { loadUsage, renderUsage } from './js/usage.js';
import { onSessionExpired, api } from './js/api.js';
import { showAuth, enter } from './js/auth.js';
import { onOverview } from './js/overview.js';
import { applySettings, configureGateway } from './js/navigation.js';
import { syncBrowserTest } from './js/registration.js';
import { renderJobs } from './js/jobs.js';
import { renderGroupSettings } from './js/groups.js';

$('api-base').textContent = apiBase;

$('account-status-filter').addEventListener('change', () => { state.accountFilter = $('account-status-filter').value; render(); });
$('account-group-filter').addEventListener('change', () => { state.accountGroup = $('account-group-filter').value; render(); });
$('account-search').addEventListener('input', () => renderAccounts(openAccount));
$('managed-add').onclick = () => openAccount();
$('add-button').onclick = () => {
  if (state.tab === 'accounts') return state.capy2api ? openDirect() : openAccount();
  if (state.tab === 'keys') return openKey();
  openProxy();
};
for (const button of document.querySelectorAll('[data-close]')) button.addEventListener('click', () => $(button.dataset.close).close());
$('copy-base').addEventListener('click', async () => {
  toast(await copy(apiBase) ? 'API 地址已复制' : '请选中 API 地址后手动复制');
});
function render() {
  renderGroupSettings();
  renderAccounts(openAccount);
  renderKeys();
  renderProxies();
  if (state.tab === 'usage') renderUsage();
}

onSessionExpired(() => showAuth(false));
onOverview(async (result, previousSettings) => {
  configureGateway(result.capy2api === true);
  $('device-hint').hidden = !state.capy2api || result.deviceTunnel !== false;
  if (state.settings === previousSettings) applySettings(result.settings);
  if (state.tab === 'registration') syncBrowserTest();
  if (state.tab === 'usage') await loadUsage();
  renderJobs();
  $('page-error').hidden = true;
  render();
  renderCounts();
  refreshGateway();
});

try {
  const current = await api('/session');
  if (current.authenticated) await enter(current);
  else showAuth(current.setup);
} catch (error) {
  showAuth(false);
  $('auth-error').textContent = error.message;
}
