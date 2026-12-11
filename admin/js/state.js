export const apiBase = `${location.origin}/v1`;
export const developerTabs = ['registration'];
export const defaultSettings = Object.freeze({ heartbeatIntervalSeconds: 60, developerMode: false });

export const state = {
  csrf: '', setup: false,
  tab: 'accounts', accountFilter: 'all',
  accounts: [], keys: [], proxies: [], jobs: [],
  health: null, usage: null, settings: defaultSettings,
  job: null, relogin: null, editingKey: null,
};
