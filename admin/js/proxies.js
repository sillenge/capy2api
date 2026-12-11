import { $, rowText, status, formatDate, action, toast, showError } from './ui.js';
import { state } from './state.js';
import { toggleAction } from './table-actions.js';
import { api } from './api.js';
import { refresh } from './overview.js';

export function renderProxies() {
  $('proxies-body').replaceChildren();
  $('proxies-empty').hidden = Boolean(state.proxies.length);
  for (const proxy of state.proxies) {
    const row = $('proxies-body').insertRow();
    rowText(row.insertCell(), proxy.name, proxy.scheme.toUpperCase());
    const address = row.insertCell();
    address.textContent = proxy.address;
    address.title = '认证信息已隐藏';
    const healthCell = row.insertCell();
    if (!proxy.enabled) status(healthCell, '已停用', 'off');
    else if (proxy.health === 'healthy') status(healthCell, '探测正常');
    else if (proxy.health === 'unhealthy') status(healthCell, '探测异常', 'off');
    else if (proxy.health === 'checking') status(healthCell, '探测中', 'wait');
    else status(healthCell, '尚未探测', 'wait');
    if (proxy.egressIP) {
      const detail = document.createElement('div');
      detail.className = 'row-detail';
      detail.textContent = `最近出口 IP：${proxy.egressIP}`;
      detail.title = proxy.checkedAt ? `探测时间：${formatDate(proxy.checkedAt)}` : '探测时间未知';
      healthCell.append(detail);
    } else if (proxy.healthError) {
      const detail = document.createElement('div');
      detail.className = 'row-detail';
      detail.textContent = proxy.healthError;
      healthCell.append(detail);
    }
    const actions = row.insertCell();
    actions.className = 'actions';
    toggleAction(actions, 'proxies', proxy);
    action(actions, '删除', async () => {
      if (!window.confirm(`删除代理「${proxy.name}」？`)) return;
      await api(`/proxies/${proxy.id}/delete`, {});
      await refresh();
    }, true);
  }
}
$('empty-add-proxy').addEventListener('click', () => openProxy());
export function openProxy() {
  $('proxy-form').reset();
  $('proxy-error').textContent = '';
  $('proxy-dialog').showModal();
}
$('proxy-dialog').addEventListener('close', () => { $('proxy-url').value = ''; });
$('proxy-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  $('proxy-submit').disabled = true;
  $('proxy-error').textContent = '';
  try {
    await api('/proxies', { name: $('proxy-name').value, url: $('proxy-url').value });
    $('proxy-dialog').close();
    toast('IP 代理已加入轮换池');
    await refresh();
  } catch (error) { $('proxy-error').textContent = error.message; }
  finally { $('proxy-submit').disabled = false; }
});
$('probe-proxies').addEventListener('click', async () => {
  $('probe-proxies').disabled = true;
  try {
    await api('/proxy-health/probe', {});
    toast('出口 IP 探测已开始');
    await refresh();
  } catch (error) { showError(error.message); }
  finally { $('probe-proxies').disabled = Boolean(state.health?.proxies?.running); }
});
