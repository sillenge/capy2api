import { el, check, tick } from './helpers.js';

export async function testGroups(writes) {
  const tab = name => document.querySelector(`[data-tab="${name}"]`);
  const waitFor = async (condition, message) => {
    for (let index = 0; index < 30; index++) {
      if (condition()) return;
      await tick();
    }
    throw new Error(message);
  };
  const openDelete = group => {
    const item = [...el('group-list').children].find(node => node.textContent.includes(group));
    if (!item) throw new Error(`找不到分组 ${group}`);
    item.querySelector('.text-button.danger').click();
  };
  const submitDelete = async (expectedGroup, expectedMode) => {
    el('group-delete-submit').click();
    await waitFor(() => !el('group-delete-dialog').open, '删除分组后未关闭对话框');
    check(writes.at(-1).url === '/admin/api/account-groups/delete' &&
      writes.at(-1).body.group === expectedGroup && writes.at(-1).body.mode === expectedMode,
      '删除分组时提交所选账号处理方式');
    await waitFor(() => !el('group-list').textContent.includes(expectedGroup), '删除后分组仍显示');
  };

  tab('accounts').click();
  check(!el('accounts-panel').hidden && el('accounts-panel').contains(el('group-settings')) &&
    !el('settings-panel').contains(el('group-settings')), '账号分组管理位于账号选项卡');
  check(el('group-list').textContent.includes('vip'), '分组列表显示已有分组');

  const before = writes.length;
  el('group-name').value = 'team-a';
  el('group-add').click();
  await waitFor(() => writes.length > before, '新建分组未提交');
  check(writes.at(-1).url === '/admin/api/account-groups' &&
    writes.at(-1).body.groups.includes('team-a') && writes.at(-1).body.defaultGroup === 'default',
    '在账号选项卡新建分组');
  await waitFor(() => el('group-list').textContent.includes('team-a') && el('group-name').value === '',
    '新建分组未显示或名称未清空');

  // 删除分组：默认把账号移动到目标分组
  openDelete('team-a');
  check(el('group-delete-dialog').open && el('group-delete-title').textContent.includes('team-a') &&
    el('group-delete-target').value === 'default' && !el('group-delete-target').disabled,
    '删除分组时默认把账号移动到默认分组');
  check([...el('group-delete-target').options].some(option => option.value === 'vip'), '目标分组列表包含其他分组');
  document.querySelector('input[name="group-delete-mode"][value="delete"]').click();
  check(el('group-delete-target').disabled && el('group-delete-submit').textContent === '删除分组和账号',
    '删除分组内账号时不需要目标分组');
  document.querySelector('input[name="group-delete-mode"][value="move"]').click();
  check(!el('group-delete-target').disabled && el('group-delete-submit').textContent === '删除分组', '切回移动账号');
  await submitDelete('team-a', 'move');
  check(writes.at(-1).body.targetGroup === 'default', '移动账号时提交目标分组');
  check([...el('account-group-filter').options].every(option => option.value !== 'team-a'),
    '删除分组后账号筛选同步更新');

  // 删除分组：连同账号一起删除
  el('group-name').value = 'team-b';
  el('group-add').click();
  await waitFor(() => el('group-list').textContent.includes('team-b'), '第二个新分组未显示');
  openDelete('team-b');
  document.querySelector('input[name="group-delete-mode"][value="delete"]').click();
  const confirm = window.confirm;
  let prompt = '';
  window.confirm = message => { prompt = message; return true; };
  try {
    el('group-delete-submit').click();
    await waitFor(() => !el('group-delete-dialog').open, '删除分组和账号后未关闭对话框');
  } finally { window.confirm = confirm; }
  check(prompt.includes('team-b'), '删除分组内账号前二次确认');
  check(writes.at(-1).url === '/admin/api/account-groups/delete' &&
    writes.at(-1).body.group === 'team-b' && writes.at(-1).body.mode === 'delete',
    '删除分组时可选择删除组内账号');
  await waitFor(() => !el('group-list').textContent.includes('team-b'), '删除后分组仍显示');
}
