import { el, check, tick } from './helpers.js';

export async function testMailboxFilter() {
  const filter = el('mail-status-filter');
  const list = el('mail-account-list');
  const all = el('mail-all');
  const start = el('mail-login-checked');
  const remove = el('mail-remove-checked');
  const count = el('mail-checked-count');
  function choose(value) {
    filter.value = value;
    filter.dispatchEvent(new Event('change'));
    check(filter.value === value && start.disabled && remove.disabled, '切换状态清空批量选择');
  }
  const bulk = el('mail-bulk');
  bulk.style.width = '228px';
  const left = start.getBoundingClientRect(), right = remove.getBoundingClientRect();
  check(left.width === right.width && left.top === right.top && left.right < right.left &&
    filter.getBoundingClientRect().bottom <= left.top && bulk.scrollWidth <= bulk.clientWidth, '窄栏筛选和批量操作布局');
  bulk.style.width = '';
  const total = list.children.length;
  all.click();
  choose('disconnected');
  check([...list.children].every(row => row.textContent.includes('⚪ 未连接')), '仅显示未连接邮箱');
  choose('connecting');
  check(!el('mail-filter-empty').hidden && count.textContent === '0/0' && all.disabled, '无匹配邮箱时提示并禁用全选');
  el('mail-index-refresh').click();
  check(list.children.length === 1 && list.textContent.includes('🔵 连接中'), '刷新时实时进入连接中列表');
  all.click();
  await tick();
  check(!list.children.length && remove.disabled && count.textContent === '0/0', '状态变化后移出并取消选中');
  choose('connected');
  check(list.textContent.includes('signup@example.test') && !list.textContent.includes('fresh@example.test'), '筛选已连接');
  choose('failed');
  check(list.textContent.includes('fresh@example.test') && el('mail-current-status').textContent === '🟢 已连接', '筛选失败邮箱不改变当前邮箱');
  all.click();
  check(count.textContent === '1/1' && !el('mail-force-option').hidden, '只全选筛选结果');
  start.click();
  check(el('mail-import-result').textContent.includes('跳过 1'), '批量登录仅处理筛选结果');
  const confirm = window.confirm;
  try {
    window.confirm = message => message.includes('将 1 个邮箱');
    remove.click();
    await tick();
  } finally { window.confirm = confirm; }
  choose('');
  check(list.children.length === total - 1 && !list.textContent.includes('fresh@example.test') &&
    list.textContent.includes('signup@example.test'), '批量移除不影响隐藏邮箱');
  choose('failed');
}
