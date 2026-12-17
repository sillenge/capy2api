import { el, check, tick } from './helpers.js';

export async function testMailboxFilter() {
  const filter = el('mail-status-filter');
  const list = el('mail-account-list');
  const all = el('mail-all');
  const remove = el('mail-remove-checked');
  const count = el('mail-checked-count');
  check(!el('mail-login-checked') && !el('mail-login-stop') && !el('mail-force'), '已移除批量授权登录控件');
  check(['unconfigured', 'pending', 'loading', 'ready', 'failed'].every(value =>
    [...filter.options].some(option => option.value === value)), '筛选包含新的读取状态');
  function choose(value) {
    filter.value = value;
    filter.dispatchEvent(new Event('change'));
    check(filter.value === value && remove.disabled && count.textContent.startsWith('0/'), '切换状态清空批量选择');
  }
  const total = list.children.length;
  all.click();
  check(all.checked && count.textContent === `${total}/${total}`, '全选只针对当前列表');
  choose('unconfigured');
  check([...list.children].every(row => row.textContent.includes('未保存令牌')), '仅显示未保存令牌的邮箱');
  choose('ready');
  check([...list.children].every(row => !row.textContent.includes('未保存令牌')), '筛选已读取邮箱');
  choose('');
  check(list.children.length === total, '清空筛选恢复全部邮箱');
  const confirm = window.confirm;
  try {
    all.click();
    window.confirm = message => message.includes(`将 ${total} 个邮箱`);
    remove.click();
    await tick();
  } finally { window.confirm = confirm; }
  check(list.children.length === 0 && count.textContent === '0/0', '批量移除清空当前邮箱');
}
