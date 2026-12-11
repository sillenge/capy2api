import { toast } from '../ui.js';
import { api } from '../api.js';
import { state } from '../state.js';

// Never serialize mailIndexes: it also contains session handles and message summaries.
export const mailIndexes = new Map();
export const savedMailboxes = new Map();

// Account forms only need addresses, not inbox handles or authorization metadata.
export function fillAddressPicker(select) {
  const known = new Set(state.accounts.map(account => account.email?.toLowerCase()));
  const options = [new Option('请选择邮箱地址', '')];
  for (const { user } of savedMailboxes.values()) {
    if (!known.has(user.toLowerCase())) options.push(new Option(user, user));
  }
  select.replaceChildren(...options);
}

const mailboxListKey = 'capy-admin-mailbox-profiles';

// Migrate only the three fields the old browser list was allowed to persist.
export async function restoreMailboxList(session) {
  let legacy;
  try { legacy = localStorage.getItem(mailboxListKey); } catch { /* Storage may be disabled. */ }
  if (legacy) {
    try {
      const profiles = [];
      for (const row of JSON.parse(legacy)) {
        if (!row || typeof row.user !== 'string' || typeof row.provider !== 'string' || typeof row.clientId !== 'string') continue;
        const profile = mailboxProfile(row.user, row.provider, row.clientId);
        if (profile) profiles.push(profile);
      }
      if (profiles.length) await api('/mailbox-profiles/import', { profiles });
      if (state.csrf !== session) return [];
      if (localStorage.getItem(mailboxListKey) === legacy) localStorage.removeItem(mailboxListKey);
    } catch (error) {
      if (state.csrf !== session) return [];
      toast('迁移本机邮箱列表失败，已保留原数据：' + error.message);
    }
  }
  return api('/mailbox-profiles');
}

export const checkedMailboxes = new Set();
export function inboxKey(box) {
  return JSON.stringify([box.host.toLowerCase(), box.port, box.user.toLowerCase()]);
}

const mailboxAddressPattern = /^[^\s\p{C}@,;<>:]+@[^\s\p{C}@,;<>:]+\.[a-z]{2,}$/iu;
const outlookClientPattern = /^[\da-f]{8}-(?:[\da-f]{4}-){3}[\da-f]{12}$/i;
function parseMailboxProfile(line) {
  if (line.includes('----')) {
    const columns = line.split('----');
    if (columns.length !== 4 || !columns[2].trim() || columns[3].trim().length > 16384) return null;
    const profile = mailboxProfile(columns[0].trim(), 'outlook', columns[2].trim());
    return profile ? { ...profile, refreshToken: columns[3].trim() } : null;
  }
  const parts = line.split(/\s+-\s+/);
  return parts.length <= 3 ? mailboxProfile(...parts) : null;
}

function mailboxProfile(user, type = 'auto', clientId = '') {
  const provider = type.toLowerCase();
  if (!['auto', 'outlook', 'icloud', 'gmail', 'qq', '163', '126'].includes(provider) ||
      (clientId && (provider !== 'outlook' || !outlookClientPattern.test(clientId))) ||
      user.length > 254 || !mailboxAddressPattern.test(user)) return null;
  return { user, provider, clientId };
}

export async function importAddresses(addresses, session) {
  const pending = new Map();
  let invalid = 0, duplicate = 0;
  for (const value of addresses) {
    if (!value.trim()) continue;
    const profile = parseMailboxProfile(value.trim());
    if (!profile) { invalid++; continue; }
    const key = profile.user.toLowerCase();
    if (pending.has(key)) { duplicate++; continue; }
    pending.set(key, profile);
  }
  const { profiles, updated } = pending.size
    ? await api('/mailbox-profiles/import', { profiles: [...pending.values()] })
    : { profiles: [], updated: 0 };
  if (state.csrf !== session) return;
  const visible = new Map([...mailIndexes].map(([key, box]) => [box.user.toLowerCase(), key]));
  let firstKey = '';
  for (const profile of profiles) {
    const address = profile.user.toLowerCase();
    savedMailboxes.set(address, profile);
    const key = visible.get(address) || address;
    // Do not overwrite the live configuration of an existing session grant.
    if (key === address) mailIndexes.set(key, { ...profile });
    firstKey ||= key;
  }
  return { firstKey, added: profiles.length - updated, updated, duplicate: duplicate + pending.size - profiles.length, invalid };
}

export const inbox = { selected: '', view: 'inbox', active: null, controller: null, connecting: null, batch: null };

// Refreshing a snapshot must not change the current view or read the connection form.
export function storeMailIndex(key, index, inboxId, config) {
  const previous = mailIndexes.get(key);
  const identity = mail => JSON.stringify([mail.folder, mail.validity, mail.uid]);
  const old = new Map(previous?.messages?.map(mail => [identity(mail), mail]));
  for (const mail of index.messages) {
    const match = old.get(identity(mail));
    mail.starred = match?.starred;
    mail.archived = match?.archived;
  }
  const { provider, folders, auth, clientId, tenant } = config;
  mailIndexes.set(key, { ...index, inboxId, provider, folders, auth, clientId, tenant, updated: Date.now() });
}
