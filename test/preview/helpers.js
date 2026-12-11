export const el = id => document.getElementById(id);
export const check = (ok, message) => { if (!ok) throw new Error(message); };
export const tick = () => new Promise(resolve => setTimeout(resolve, 0));

export function checkMailboxStatus(expected) {
  const active = el('mail-account-list').querySelector('.active .mail-auth-status');
  check(active?.textContent === expected && el('mail-current-status').textContent === expected,
    `邮箱列表和当前邮箱标题应同步显示「${expected}」`);
}
