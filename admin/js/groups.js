import { state } from './state.js';
import { $, toast } from './ui.js';
import { api } from './api.js';
import { refresh } from './overview.js';

const groupNamePattern = /^[A-Za-z0-9][A-Za-z0-9_-]{0,47}$/;
let deleting = '';
let renderedSignature = '';

function groupAccounts(group) {
  return state.accounts.filter((account) => (account.group || state.defaultGroup) === group);
}

function groupKeys(group) {
  return state.keys.filter((key) => key.group === group);
}

export function renderGroupSettings() {
  const signature = JSON.stringify([
    state.groups, state.defaultGroup,
    state.accounts.map((account) => account.group || state.defaultGroup),
    state.keys.map((key) => key.group),
  ]);
  if (signature === renderedSignature) return;
  renderedSignature = signature;
  const list = $('group-list');
  list.replaceChildren();
  for (const group of state.groups) {
    const item = document.createElement('li');
    const choice = document.createElement('label');
    choice.className = 'demo-choice';
    const radio = document.createElement('input');
    radio.type = 'radio';
    radio.name = 'group-default';
    radio.checked = group === state.defaultGroup;
    radio.addEventListener('change', () => {
      if (radio.checked) saveGroups(state.groups, group);
    });
    choice.append(radio, document.createTextNode(`${group} · ${groupAccounts(group).length} 个账号`));
    item.append(choice);
    if (group === state.defaultGroup) {
      const badge = document.createElement('span');
      badge.className = 'muted';
      badge.textContent = '默认分组';
      item.append(badge);
    } else {
      const remove = document.createElement('button');
      remove.type = 'button';
      remove.className = 'text-button danger';
      remove.textContent = '删除';
      remove.addEventListener('click', () => openDeleteGroup(group));
      item.append(remove);
    }
    list.append(item);
  }
}

async function saveGroups(groups, defaultGroup) {
  $('group-error').textContent = '';
  try {
    const result = await api('/account-groups', { groups, defaultGroup });
    state.groups = result.groups;
    state.defaultGroup = result.defaultGroup;
    renderGroupSettings();
    toast('账号分组已更新');
    await refresh();
  } catch (error) {
    $('group-error').textContent = error.message;
  }
}

$('group-add').addEventListener('click', () => {
  const name = $('group-name').value.trim();
  if (!name) { $('group-error').textContent = '请填写分组名称'; return; }
  if (!groupNamePattern.test(name)) {
    $('group-error').textContent = '分组名称只能包含字母、数字、下划线和短横线，且以字母或数字开头';
    return;
  }
  if (state.groups.includes(name)) { $('group-error').textContent = '分组名称已存在'; return; }
  if (state.groups.length >= 100) { $('group-error').textContent = '账号分组最多 100 个'; return; }
  $('group-name').value = '';
  saveGroups([...state.groups, name], state.defaultGroup);
});

function deleteMode() {
  return document.querySelector('input[name="group-delete-mode"]:checked').value;
}

function syncDeleteMode() {
  const remove = deleteMode() === 'delete';
  $('group-delete-target-label').hidden = remove;
  $('group-delete-target').disabled = remove;
  $('group-delete-submit').textContent = remove ? '删除分组和账号' : '删除分组';
}

function openDeleteGroup(group) {
  deleting = group;
  const accounts = groupAccounts(group).length;
  const keys = groupKeys(group).length;
  $('group-delete-title').textContent = `删除分组「${group}」`;
  $('group-delete-summary').textContent = accounts || keys
    ? `该分组中有 ${accounts} 个账号、${keys} 把密钥。请选择如何处理这些账号。`
    : '该分组中没有账号，删除后无法恢复。';
  const target = $('group-delete-target');
  target.replaceChildren(...state.groups.filter((name) => name !== group).map((name) => new Option(name, name)));
  target.value = state.defaultGroup;
  document.querySelector('input[name="group-delete-mode"][value="move"]').checked = true;
  $('group-delete-error').textContent = '';
  syncDeleteMode();
  $('group-delete-dialog').showModal();
}

for (const radio of document.querySelectorAll('input[name="group-delete-mode"]')) radio.addEventListener('change', syncDeleteMode);

$('group-delete-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  const mode = deleteMode();
  const targetGroup = $('group-delete-target').value;
  const accounts = groupAccounts(deleting).length;
  if (mode === 'delete' && !window.confirm(`确定删除分组「${deleting}」及其中的 ${accounts} 个账号？账号凭据、本地数据和绑定密钥会一并删除，且无法恢复。`)) return;
  const submit = $('group-delete-submit');
  submit.disabled = true;
  $('group-delete-error').textContent = '';
  try {
    const result = await api('/account-groups/delete', { group: deleting, mode, targetGroup });
    state.groups = result.groups;
    state.defaultGroup = result.defaultGroup;
    $('group-delete-dialog').close();
    renderGroupSettings();
    const summary = result.deleted
      ? `已删除分组「${deleting}」和 ${result.deleted} 个账号`
      : `已删除分组「${deleting}」，${result.moved} 个账号已移动`;
    toast(result.revokedKeys ? `${summary}，撤销 ${result.revokedKeys} 把密钥` : summary);
    await refresh();
  } catch (error) {
    $('group-delete-error').textContent = error.message;
  } finally {
    submit.disabled = false;
  }
});
