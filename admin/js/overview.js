import { state } from './state.js';
import { api } from './api.js';
import { showError } from './ui.js';

let refreshTimer;
let refreshing = false;

let renderOverview;
export function onOverview(handler) { renderOverview = handler; }
export function stopRefresh() { clearTimeout(refreshTimer); }

export async function refresh() {
  clearTimeout(refreshTimer);
  if (!state.csrf || refreshing) return;
  refreshing = true;
  try {
    const previousSettings = state.settings;
    const result = await api('/overview');
    state.accounts = result.accounts;
    state.keys = result.keys;
    state.proxies = result.proxies || [];
    state.health = result.health || null;
    state.jobs = result.jobs || [];
    state.groups = result.groups?.length ? result.groups : ['default'];
    state.defaultGroup = result.defaultGroup || 'default';
    state.pools = result.pools || null;
    state.browserConfigured = result.browserTest === true;
    state.browserWindow = result.browserWindow === true;
    // A settings save may have completed while this overview was in flight.
    await renderOverview(result, previousSettings);
  } catch (error) { if (state.csrf) showError(error.message); }
  finally {
    refreshing = false;
    if (state.csrf) refreshTimer = setTimeout(refresh, 5000);
  }
}
