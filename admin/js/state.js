export const apiBase = `${location.origin}/v1`;
export const developerTabs = ['registration'];
export const defaultSettings = Object.freeze({ heartbeatIntervalSeconds: 60, developerMode: false, loginConcurrency: 5, registrationConcurrency: 1 });

export const state = {
  csrf: '', setup: false,
  tab: 'accounts', accountFilter: 'all', accountGroup: 'all',
  accounts: [], keys: [], proxies: [], jobs: [], groups: ['default'], defaultGroup: 'default',
  health: null, usage: null, settings: defaultSettings,
  job: null, relogin: null, editingKey: null, pools: null,
};
