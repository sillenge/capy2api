import { state } from './state.js';
import { api } from './api.js';
import { refresh } from './overview.js';
import { $, formatCount, formatTokens, rowText, status, formatDate, showError } from './ui.js';

function formatPercent(value) {
  return value == null ? '—' : `${(value * 100).toFixed(1)}%`;
}

function seconds(ms) {
  return ms == null ? '—' : `${ms / 1000} s`;
}

function renderMetrics(row, request) {
  const { firstTokenMs, durationMs, inputTokens, outputTokens, cachedInputTokens } = request;
  const cells = $('usage-metrics').content.cloneNode(true);
  cells.querySelector('.usage-first').textContent = seconds(firstTokenMs);
  cells.querySelector('.usage-duration').textContent = seconds(durationMs);
  cells.querySelector('.usage-tps').textContent = outputTokens != null && durationMs > 0
    ? `${(outputTokens * 1000 / durationMs).toFixed(1)} tok/s` : '—';

  const hitRate = cachedInputTokens != null && inputTokens > 0 ? cachedInputTokens / inputTokens : null;
  function stat(selector, display, exact = display) {
    const item = cells.querySelector(selector);
    item.querySelector('span').textContent = display;
    item.title += `：${exact}`;
    item.setAttribute('aria-label', item.title);
  }
  stat('.usage-input', formatTokens(inputTokens), formatCount(inputTokens));
  stat('.usage-output', formatTokens(outputTokens), formatCount(outputTokens));
  stat('.usage-cache', formatTokens(cachedInputTokens, 10000), formatCount(cachedInputTokens));
  stat('.usage-hit', formatPercent(hitRate));
  row.append(cells);
}

let loading = false;
function renderPagination() {
  const { page = 1, size = 20, total = 0 } = state.usage || {};
  const pages = Math.max(1, Math.ceil(total / size));
  $('usage-count').textContent = `共 ${formatCount(total)} 条`;
  $('usage-page').textContent = `${page} / ${pages}`;
  if (!loading) $('usage-page-size').value = String(size);
  $('usage-page-size').disabled = loading;
  $('usage-prev').disabled = loading || page <= 1;
  $('usage-next').disabled = loading || page >= pages;
  $('usage-refresh').disabled = loading;
}

export async function loadUsage(page = state.usage?.page ?? 1, size = state.usage?.size ?? 20) {
  if (loading) return;
  loading = true;
  renderPagination();
  try {
    const result = await api(`/usage?limit=${size}&offset=${(page - 1) * size}`);
    state.usage = { ...result, page, size };
  } finally {
    loading = false;
    renderPagination();
  }
}

async function changePage(page, size) {
  try {
    await loadUsage(page, size);
    renderUsage();
  } catch (error) { showError(error.message); }
}

$('usage-refresh').addEventListener('click', async () => {
  const button = $('usage-refresh');
  button.disabled = true;
  button.setAttribute('aria-busy', 'true');
  try { await refresh(); }
  finally {
    button.removeAttribute('aria-busy');
    button.disabled = loading;
  }
});
$('usage-page-size').addEventListener('change', event => changePage(1, Number(event.target.value)));
$('usage-prev').addEventListener('click', () => changePage(state.usage.page - 1));
$('usage-next').addEventListener('click', () => changePage(state.usage.page + 1));

function healthStatusLabel(value) {
  return ({ healthy: '正常', unhealthy: '异常', checking: '探测中', disabled: '已停用', unknown: '未探测' })[value] || '未探测';
}

export function renderUsage() {
  const summary = state.usage?.summary;
  $('usage-requests').textContent = formatCount(summary?.requests);
  $('usage-success-rate').textContent = summary ? formatPercent(summary.successRate) : '—';
  $('usage-duration').textContent = seconds(summary?.averageDurationMs);
  $('usage-token-totals').textContent = summary ? `${formatTokens(summary.inputTokens)} / ${formatTokens(summary.outputTokens)}` : '—';
  $('usage-cached-tokens').textContent = summary?.cacheReportedCount ? formatTokens(summary.cachedInputTokens, 10000) : '—';
  $('usage-cache-rate').textContent = summary ? formatPercent(summary.cachedTokenRate) : '—';
  $('usage-cache-samples').textContent = summary ? `${formatCount(summary.cacheReportedCount)} 个请求有缓存统计` : '';
  $('usage-token-rate').textContent = summary?.tokenRateSamples ? `${summary.averageTokenRate.toFixed(1)} tok/s` : '—';
  $('usage-token-rate-samples').textContent = summary ? `基于 ${formatCount(summary.tokenRateSamples)} 个请求的总耗时` : '';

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
    rows.push({ id: proxy.id, name: proxy.name, status: proxy.enabled ? (result?.status || proxy.health) : 'disabled', egressIP: result?.egressIP || proxy.egressIP, latencyMs: result?.latencyMs ?? proxy.latencyMs, checkedAt: result?.checkedAt || proxy.checkedAt, error: result?.error || proxy.healthError });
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
    row.insertCell().textContent = seconds(item.latencyMs);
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
        meta.textContent = `HTTP ${route.attempts} 次 · 传输失败 ${route.failures} 次`;
        routesCell.append(detail, meta);
      }
    } else routesCell.textContent = '—';
    if (request.accountAttempts) {
      const info = document.createElement('div');
      info.className = 'row-detail';
      info.textContent = `换号 ${request.accountAttempts - 1} 次 · 末次轮询 ${request.metrics?.pollCount || '—'} 次${request.retryBlocked ? ' · 重试熔断' : ''}`;
      info.title = `请求 ID：${request.requestId} · 调度 ${request.scheduleMs ?? 0}ms · 创建对话 ${request.metrics?.createJamMs ? request.metrics.createJamMs + 'ms' : '—'}`;
      routesCell.append(info);
    }
    renderMetrics(row, request);
  }
}
