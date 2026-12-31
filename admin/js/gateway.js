import { $, formatCount, formatDate, formatTokens, status, toast, showError, action, copy } from './ui.js';
import { state } from './state.js';
import { accounts, keys } from './inventory.js';
import { api } from './api.js';

const pct = n => n == null ? '—' : `${(100 * n).toFixed(1)}%`;
const ms = n => n == null ? '—' : n >= 1000 ? `${(n / 1000).toFixed(2)} s` : `${Math.round(n)} ms`;
const clock = date => date ? new Date(date).toLocaleTimeString('zh-CN', { hour12: false }) : '—';
const currency = value => value == null ? '—' : `$${Number(value).toFixed(2)}`;
const put = (id, value) => { $(id).textContent = value; };
function node(tag, value) {
  const el = document.createElement(tag);
  el.textContent = value ?? '—';
  return el;
}
function facts(id, rows) {
  $(id).replaceChildren(...rows.flatMap(([name, value]) => [node('dt', name), node('dd', value)]));
}
function table(id, rows, message = '暂无请求记录') {
  const body = $(id);
  body.replaceChildren();
  if (!rows.length) {
    const cell = body.insertRow().insertCell();
    cell.colSpan = body.closest('table').tHead.rows[0].cells.length;
    cell.className = 'no-data';
    cell.textContent = message;
  }
  for (const values of rows) {
    const tr = body.insertRow();
    for (const item of values) {
      const cell = tr.insertCell();
      if (item instanceof Node) cell.append(item);
      else cell.textContent = item ?? '—';
    }
  }
}
function outcome(e) {
  const wrap = document.createElement('span');
  status(wrap, e.ok ? '成功' : e.outcome || '失败', e.ok ? '' : 'wait');
  wrap.title = [e.status, e.error_code, e.request_id].filter(Boolean).join(' · ');
  return wrap;
}
function trend(events) {
  const bins = Array.from({ length: 12 }, () => [0, 0]);
  const start = Date.now() - 3600000;
  for (const event of events) {
    const index = Math.floor((Date.parse(event.time) - start) / 300000);
    if (bins[index]) bins[index][event.ok ? 0 : 1]++;
  }
  const max = Math.max(1, ...bins.map(([ok, bad]) => ok + bad));
  const chart = $('trend');
  const canvas = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  canvas.setAttribute('viewBox', '0 0 560 156');
  function shape(name, attrs, label) {
    const part = document.createElementNS(canvas.namespaceURI, name);
    for (const [key, value] of Object.entries(attrs)) part.setAttribute(key, value);
    if (label != null) part.textContent = label;
    canvas.append(part);
    return part;
  }
  for (let i = 0; i <= 4; i++) {
    const y = 12 + 30 * i;
    shape('path', { d: `M34 ${y}H553`, stroke: 'var(--border)', 'stroke-dasharray': i === 4 ? 'none' : '4 4' });
    if (Number.isInteger(max * i / 4)) shape('text', { x: 28, y: y + 4, 'text-anchor': 'end' }, max * (4 - i) / 4);
  }
  bins.forEach(([ok, bad], i) => {
    const x = 56 + i * 43;
    const time = clock(start + i * 300000).slice(0, 5);
    if (i % 2 === 0) shape('text', { x, y: 151, 'text-anchor': 'middle' }, time);
    let y = 132;
    for (const [count, color] of [[ok, 'var(--green)'], [bad, 'var(--warning)']]) {
      const height = 120 * count / max;
      y -= height;
      shape('rect', { x: x - 12, y, width: 24, height, rx: 3, fill: color });
    }
    const hit = shape('rect', { x: x - 20, y: 8, width: 40, height: 124, fill: 'transparent' });
    const title = document.createElementNS(canvas.namespaceURI, 'title');
    title.textContent = `${time} · 成功 ${ok} · 失败 ${bad}`;
    hit.append(title);
  });
  if (!bins.some(([a, b]) => a + b)) shape('text', { x: 290, y: 68, 'text-anchor': 'middle' }, '最近一小时暂无请求');
  chart.replaceChildren(canvas);
}
export function renderCounts() {
  const list = accounts();
  const tokens = keys();
  const ready = list.filter(a => a.enabled && a.ready).length;
  put('pool-indicator', ready ? `${ready} 个账号可用` : '暂无可用账号');
  $('pool-indicator').classList.toggle('wait', !ready);
  $('pool-indicator').hidden = false;
  put('kpi-accounts', `${ready} / ${list.length}`);
  put('kpi-pool', `直连 ${state.native.accounts.length} · 分组 ${state.accounts.length}`);
  put('kpi-keys', formatCount(tokens.filter(k => k.enabled).length));
  put('kpi-key-total', `共 ${tokens.length} 把访问密钥`);
}
function renderStats(o, s) {
  const server = o.server || {};
  const pool = o.pool || {};
  const q = pool.queue || {};
  const cache = server.cache || {};
  const sticky = server.sticky || {};
  const tunnel = server.tunnel || {};
  const events = [...(s.recent || [])].reverse();
  const summary = [
    ['调度策略', pool.strategy || '—'],
    ['模型策略', o.models?.allow_count ? `手动放行 ${o.models.allow_count} 个` : o.models?.ads_only ? '仅免费模型' : '全部模型'],
    ['免费模型缓存', `${server.models?.free_count || 0} 个${server.models?.free_stale ? ' · 已过期' : ''}`],
    ['请求队列', `${q.queue_depth || 0} / ${q.queue_max || 0}`],
    ['设备隧道', tunnel.enabled ? `${tunnel.online || 0} / ${tunnel.active || 0} 在线` : '未启用'],
  ];
  if (state.tab === 'home') {
    put('kpi-requests', formatCount(s.completed));
    put('kpi-inflight', `本次运行 · ${s.in_flight || 0} 进行中`);
    put('kpi-rate', s.completed ? pct(s.success_rate) : '—');
    put('kpi-latency', s.completed ? `平均耗时 ${ms(s.avg_duration_ms)}` : '暂无请求');
    facts('gateway-status', summary);
    trend(events);
    table('home-recent', events.slice(0, 8).map(e => [clock(e.time), e.model, e.key_name || '—', outcome(e), ms(e.ttft_ms ?? e.ttfb_ms), ms(e.duration_ms)]));
    return;
  }
  const archive = s.archive || {};
  const hubs = Object.values(server.realtime_hubs || {});
  const quantiles = name => s[`${name}_samples`] ? `${ms(s[`${name}_p50_ms`])} / ${ms(s[`${name}_p95_ms`])}` : '—';
  facts('metric-facts', [
    ['网关启动时间', formatDate(s.started_at)], ['完成 / 进行中', `${s.completed} / ${s.in_flight}`],
    ['成功 / 失败', `${s.succeeded} / ${s.failed}`], ['成功率 / HTTP 成功率', s.completed ? `${pct(s.success_rate)} / ${pct(s.http_success_rate)}` : '—'],
    ['平均耗时', s.completed ? ms(s.avg_duration_ms) : '—'], ['首帧 P50 / P95', quantiles('first_frame')],
    ['首字 P50 / P95', quantiles('ttft')], ['正文 P50 / P95', quantiles('first_content')],
    ['请求归档', archive.enabled ? `${archive.files} 个文件 · ${((archive.bytes || 0) / 1024).toFixed(1)} KB · 丢弃 ${archive.dropped_writes || 0}` : '未启用'],
    ['归档错误', archive.last_error || '无'],
  ]);
  facts('pool-facts', [...summary,
    ['模型缓存刷新', server.models?.free_error || clock(server.models?.free_at)],
    ['排队 / 超时 / 队满', `${q.queue_enqueued || 0} / ${q.queue_timeouts || 0} / ${q.queue_full || 0} · ${ms(q.queue_wait_avg_ms)}`],
    ['粘性会话', `${sticky.entries || 0} / ${sticky.max || 0} · 命中 ${pct(sticky.hit_rate)} · ${sticky.persisted ? '已持久化' : '内存'}`],
    ['粘性等待 / 超时 / 回退', `${q.sticky_wait_count || 0} / ${q.sticky_wait_timeouts || 0} / ${q.sticky_wait_fallbacks || 0}`],
    ['上下文缓存', `${pct(cache.cache_hit_rate)} · 读 ${formatCount(cache.cache_read_tokens)} / 入 ${formatCount(cache.input_tokens)}`],
    ['上下文窗口', cache.context_used_tokens ? `${cache.context_used_tokens} / ${cache.context_budget_tokens} · 轮换 ${cache.context_rotations || 0}` : '—'],
    ['实时连接 / 预热', `${hubs.filter(h => h.connected).length} / ${hubs.length} 在线 · ${server.prewarm_jams_ready || 0} 预热`],
    ['首轮缓存命中', `${pct(cache.fresh_cache_hit_rate)} · ${cache.fresh_turns || 0} 轮`],
    ['设备重连', formatCount(tunnel.reconnects)],
    ['工作目录', o.worktrees?.max_bytes ? `${(o.worktrees.bytes / 1048576).toFixed(1)} / ${(o.worktrees.max_bytes / 1048576).toFixed(1)} MB · ${o.worktrees.entries} 个目录` : '—'],
    ['直连账号目录', o.auth_dir],
  ]);
  const keyStats = new Map((server.keys || []).map(k => [k.name, k]));
  const completed = new Map(Object.entries(s.by_key || {}));
  const names = new Set([...keyStats.keys(), ...completed.keys()]);
  table('metric-keys', Array.from(names, name => {
    const k = keyStats.get(name);
    const stats = completed.get(name);
    return [name, formatCount(k?.accepted), formatCount(k?.rejected), formatCount(k?.in_flight),
      formatCount(stats?.requests || 0), pct(stats?.success_rate), ms(stats?.avg_duration_ms)];
  }), '暂无密钥统计');
  table('metric-body', events.map(e => {
    const session = node('span', e.session_source ? (e.sticky ? '复用' : '新对话') : '—');
    session.title = [e.jam_id, e.session_source, e.key_name].filter(Boolean).join(' · ');
    const first = node('span', `${ms(e.ttft_ms ?? e.ttfb_ms)} / ${ms(e.first_content_ms)}`);
    first.title = `首帧 ${ms(e.first_frame_ms)} · 推理 ${ms(e.first_reasoning_ms)}`;
    const hit = node('span', e.cache_input_tokens ? `${pct(e.cache_hit_rate)} / ${e.context_used_tokens || '—'}` : '—');
    hit.title = `缓存读 ${e.cache_read_tokens || 0} · 写 ${e.cache_write_tokens || 0} · 输入 ${e.cache_input_tokens || 0}`;
    return [clock(e.time), outcome(e), session, `${e.model || '—'}${e.had_tools ? ' · 工具' : ''}`, e.account, ms(e.duration_ms), first, hit, e.bytes_out, [e.client_ip, e.user_agent].filter(Boolean).join(' · ')];
  }));
}

let version = 0;
export async function refreshGateway(manual = false) {
  const tab = state.tab;
  const session = state.csrf;
  if (!session || !state.capy2api || !['home', 'logs', 'metrics', 'archive', 'models'].includes(tab)) return;
  if (!manual && (tab === 'models' || tab === 'archive')) return;
  const current = ++version;
  const active = () => session === state.csrf && current === version && state.tab === tab;
  const get = path => api(`/gateway/${path}`);
  try {
    if (tab === 'home' || tab === 'metrics') {
      const [overview, metrics] = await Promise.all([get(`overview?view=${tab}`), get('request_metrics')]);
      if (active()) renderStats(overview, metrics);
    } else if (tab === 'logs') {
      const log = await get(`logs?ch=${$('log-channel').value}`);
      if (!active()) return;
      const lines = $('log-lines');
      const atEnd = lines.scrollTop + lines.clientHeight >= lines.scrollHeight - 12;
      lines.textContent = log.entries?.map(e => `${clock(e.ts)}  [${e.ch}]  ${e.text}`).join('\n') || '暂无日志';
      if (atEnd) lines.scrollTop = lines.scrollHeight;
      put('log-note', `每 5 秒更新 · ${log.entries?.length || 0} 条${log.dropped ? ` · 已丢弃 ${log.dropped} 条较早日志` : ''}`);
    } else if (tab === 'archive') {
      const query = new URLSearchParams(new FormData($('archive-form')));
      const result = await get(`request_logs?${query}`);
      if (active()) table('archive-body', (result.entries || []).map(e => [formatDate(e.time), outcome(e), e.model, e.account, ms(e.duration_ms), [e.client_ip, e.user_agent].filter(Boolean).join(' · ')]), result.enabled ? '没有匹配记录' : '归档未启用。在网关配置中开启 log.archive 并重启后生效。');
    } else {
      $('policy-fields').disabled = true;
      put('policy-message', '');
      discover();
      const cfg = await get('config');
      if (!active()) return;
      $('free-only').checked = cfg.models.ads_only;
      $('allowed-models').value = (cfg.models.allow || []).join('\n');
      $('hidden-models').value = (cfg.models.hidden || []).join('\n');
      $('policy-fields').disabled = !cfg.writable;
      if (!cfg.writable) put('policy-message', '当前网关配置为只读');
    }
  } catch (error) { if (active()) showError(error.message); }
}
async function discover() {
  const session = state.csrf;
  if ($('discover-models').disabled) return;
  $('discover-models').disabled = true;
  $('model-rows').replaceChildren();
  put('model-message', '正在获取模型…');
  try {
    const { free = [] } = await api('/gateway/models');
    if (session !== state.csrf) return;
    put('model-message', `发现 ${free?.length || 0} 个免费模型`);
    for (const m of free || []) {
      const row = document.createElement('div');
      row.className = 'model-row';
      row.append(node('code', m.id), node('small', m.ads ? '广告支持' : '免费'));
      row.title = m.name || m.id;
      action(row, '复制', async () => toast(await copy(m.id) ? '模型 ID 已复制' : '复制失败'));
      $('model-rows').append(row);
    }
  } catch (error) { if (session === state.csrf) put('model-message', error.message); }
  finally { $('discover-models').disabled = false; }
}
$('discover-models').onclick = discover;
$('policy-form').onsubmit = async event => {
  event.preventDefault();
  const lines = id => $(id).value.split('\n').map(line => line.trim()).filter(Boolean);
  $('policy-fields').disabled = true;
  try {
    await api('/gateway/config', { models: { ads_only: $('free-only').checked, allow: lines('allowed-models'), hidden: lines('hidden-models') } });
    put('policy-message', '');
    toast('模型策略已保存');
  } catch (error) { put('policy-message', error.message); }
  finally { $('policy-fields').disabled = false; }
};
$('log-channel').onchange = () => refreshGateway(true);
$('archive-form').onsubmit = event => { event.preventDefault(); refreshGateway(true); };
$('fetch-billing').onclick = async () => {
  const session = state.csrf;
  $('fetch-billing').disabled = true;
  try {
    const result = await api('/gateway/usage');
    if (session !== state.csrf) return;
    table('billing-body', result.accounts.map(a => {
      const tk = a.usage?.tokens;
      return [a.email || a.uid, !a.has_api_key ? '无上游 API Key' : a.error || currency(a.usage?.totals?.totalDollars),
        tk ? `${formatTokens(tk.inputTokens)} / ${formatTokens(tk.outputTokens)}` : '—',
        a.balance?.unlimited ? '不限' : a.balance && a.balance.remainingDollars == null ? '无余额（免费额度）' : currency(a.balance?.remainingDollars)];
    }), '没有直连账号');
  } catch (err) { showError(err.message); }
  finally { $('fetch-billing').disabled = false; }
};
