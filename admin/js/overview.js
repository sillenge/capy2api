import { state } from './state.js';
import { api } from './api.js';
import { showError } from './ui.js';

let refreshTimer;
let pending;
let refreshAgain = false;

let renderOverview;
export function onOverview(handler) { renderOverview = handler; }
export function stopRefresh() { clearTimeout(refreshTimer); }

// A mutation may finish during polling. Coalesce concurrent callers but
// always fetch again after the in-flight response instead of losing the write.
export function refresh() {
  clearTimeout(refreshTimer);
  if (!state.csrf) return;
  if (pending) {
    refreshAgain = true;
    return pending;
  }
  pending = poll();
  return pending;
}

async function poll() {
  try {
    do {
      refreshAgain = false;
      await loadOverview(state.csrf);
    } while (state.csrf && refreshAgain);
  } finally {
    pending = null;
    if (state.csrf) refreshTimer = setTimeout(refresh, 5000);
  }
}

async function loadOverview(session) {
  try {
    const previousSettings = state.settings;
    const result = await api('/overview');
    if (session !== state.csrf || refreshAgain) return;
    state.native = result.native || { accounts: [], keys: [] };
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
  } catch (error) { if (state.csrf === session) showError(error.message); }
}
