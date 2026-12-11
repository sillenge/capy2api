import { state } from './state.js';
import { $, formatCount, rowText, status, formatDate } from './ui.js';

function formatPercent(value) {
  return value == null ? '—' : `${(value * 100).toFixed(1)}%`;
}

function healthStatusLabel(value) {
  return ({ healthy: '正常', unhealthy: '异常', checking: '探测中', disabled: '已停用', unknown: '未探测' })[value] || '未探测';
}

export function renderUsage() {
  const summary = state.usage?.summary;
  $('usage-requests').textContent = formatCount(summary?.requests);
  $('usage-success-rate').textContent = summary ? formatPercent(summary.successRate) : '—';
  $('usage-duration').textContent = summary ? `${formatCount(summary.averageDurationMs)} ms` : '—';
  $('usage-token-totals').textContent = summary ? `${formatCount(summary.inputTokens)} / ${formatCount(summary.outputTokens)}` : '—';
  $('usage-cached-tokens').textContent = summary ? formatCount(summary.cachedInputTokens) : '—';
  $('usage-cache-rate').textContent = summary ? formatPercent(summary.cachedTokenRate) : '—';
  $('usage-cache-samples').textContent = summary ? `${formatCount(summary.cacheReportedCount)} 个请求有缓存统计` : '';
  $('usage-token-rate').textContent = summary?.tokenRateSamples ? `${summary.averageTokenRate.toFixed(1)} token/s` : '—';
  $('usage-token-rate-samples').textContent = summary ? `基于 ${formatCount(summary.tokenRateSamples)} 个流式请求估算` : '';

  const accountHealth = state.health?.accounts;
  $('account-pool-health').textContent = accountHealth ? `${accountHealth.ready} / ${accountHealth.enabled} 可用` : '等待数据';
  $('account-pool-detail').textContent = accountHealth ? `${accountHealth.configured} 个已配置账号 · ${accountHealth.active} 个请求正在使用` : '';

  const proxyHealth = state.health?.proxies;
  const enabled = state.proxies.filter((proxy) => proxy.enabled);
  const healthy = enabled.filter((proxy) => proxy.health === 'healthy').length;
  const checking = enabled.filter((proxy) => proxy.health === 'checking').length;
  $('proxy-pool-health').textContent = enabled.length ? `${healthy} / ${enabled.length} 个代理探测正常` : '直连模式';
  const directIP = proxyHealth?.direct?.egressIP;
  const directStatus = proxyHealth?.direct?.status;
  $('proxy-pool-detail').textContent = enabled.length
    ? `${checking ? `${checking} 个正在探测 · ` : ''}直连出口最近探测：${directIP || healthStatusLabel(directStatus)}`
    : `当前没有启用代理 · 直连出口最近探测：${directIP || healthStatusLabel(directStatus)}`;
  $('probe-proxies').disabled = Boolean(proxyHealth?.running);
  $('probe-proxies').textContent = proxyHealth?.running ? '正在探测…' : '探测出口 IP';

  const healthBody = $('usage-proxies-body');
  healthBody.replaceChildren();
  const rows = [];
  if (proxyHealth?.direct) rows.push({ id: 'direct', name: '直连上游', ...proxyHealth.direct });
  for (const proxy of state.proxies) {
    const result = (proxyHealth?.proxies || []).find((item) => item.id === proxy.id);
    rows.push({ id: proxy.id, name: proxy.name, status: proxy.enabled ? (result?.status || proxy.health) : 'disabled', egressIP: result?.egressIP || proxy.egressIP, latencyMs: result?.latencyMs || proxy.latencyMs, checkedAt: result?.checkedAt || proxy.checkedAt, error: result?.error || proxy.healthError });
  }
  for (const item of rows) {
    const row = healthBody.insertRow();
    rowText(row.insertCell(), item.name, item.id === 'direct' ? '系统直连出口' : item.id);
    const stateCell = row.insertCell();
    const unhealthy = ['unhealthy', 'disabled'].includes(item.status);
    status(stateCell, healthStatusLabel(item.status), unhealthy ? 'off' : item.status === 'healthy' ? '' : 'wait');
    if (item.error) {
      const detail = document.createElement('div');
      detail.className = 'row-detail';
      detail.textContent = item.error;
      stateCell.append(detail);
    }
    row.insertCell().textContent = item.egressIP || '—';
    row.insertCell().textContent = item.latencyMs ? `${item.latencyMs} ms` : '—';
    row.insertCell().textContent = formatDate(item.checkedAt);
  }

  const requestBody = $('usage-requests-body');
  requestBody.replaceChildren();
  const requests = state.usage?.requests || [];
  $('usage-empty').hidden = Boolean(requests.length);
  for (const request of requests) {
    const row = requestBody.insertRow();
    row.insertCell().textContent = formatDate(request.at);
    rowText(row.insertCell(), request.keyName || request.keyId, request.keyId);
    rowText(row.insertCell(), request.accountName || request.accountId, request.accountId);
    const modelCell = row.insertCell();
    rowText(modelCell, request.model || '—', `HTTP ${request.status}`);
    const routesCell = row.insertCell();
    if (request.routes?.length) {
      for (const route of request.routes) {
        const detail = document.createElement('div');
        detail.className = 'row-name';
        detail.textContent = `${route.name || route.id}${route.egressIP ? ` · ${route.egressIP}（最近探测）` : ' · IP 未探测'}`;
        const meta = document.createElement('div');
        meta.className = 'row-detail';
        meta.textContent = `${route.attempts} 次尝试 · ${route.failures} 次失败`;
        routesCell.append(detail, meta);
      }
    } else routesCell.textContent = '—';
    row.insertCell().textContent = `${formatCount(request.durationMs)} ms`;
    row.insertCell().textContent = request.firstTokenMs == null ? '—' : `${request.firstTokenMs} ms`;
    const inputTokens = request.inputTokens == null ? '—' : formatCount(request.inputTokens);
    const cacheTokens = request.cachedInputTokens == null ? '未提供' : formatCount(request.cachedInputTokens);
    const outputTokens = request.outputTokens == null ? '—' : formatCount(request.outputTokens);
    rowText(row.insertCell(), `${inputTokens} / ${cacheTokens} / ${outputTokens}`, '输入 / 缓存命中 / 输出');
    const speed = request.outputTokens != null && request.firstTokenMs != null && request.durationMs > request.firstTokenMs
      ? `${(request.outputTokens / ((request.durationMs - request.firstTokenMs) / 1000)).toFixed(1)} token/s`
      : '—';
    row.insertCell().textContent = speed;
  }
}
