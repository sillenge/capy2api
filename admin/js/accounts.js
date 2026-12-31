import { accounts, directPool, directAction, openDirect, probe } from './inventory.js';
import { refresh } from './overview.js';
import { $, formatCount, formatDate, formatTokens, rowText, action, showError, syncRows, toast } from './ui.js';
import { filteredAccounts, accountStatus, renderAccountStatus } from './account-status.js';
import { state } from './state.js';
import { addBatchCheckbox, renderBatchControls } from './batch.js';
import { openKey } from './keys.js';
import { toggleAction } from './table-actions.js';
import { showJobHistory } from './job-history.js';
import { api } from './api.js';

let heartbeatTest;

function heartbeatAction(actions, cell, account, openAccount) {
  const test = heartbeatTest?.session === state.csrf ? heartbeatTest : null;
  const current = test?.id === account.id;
  if (current) {
    const line = document.createElement('div');
    line.className = 'row-detail';
    line.setAttribute('role', 'status');
    line.textContent = test.busy ? test.message : `${test.time} ${test.message}`;
    cell.append(line);
  }
  const button = document.createElement('button');
  button.type = 'button';
  button.className = 'text-button';
  button.disabled = Boolean(test?.busy) || (!account.direct && !account.enabled) || (!state.capy2api && !account.ready && account.heartbeat !== 'checking');
  button.textContent = current && test.busy ? '测试中…' : account.direct ? '连接测试' : '心跳测试';
  button.title = account.direct ? '检查登录和设备，尝试补全上游 API Key' : '立即检查账号会话，不改变账号调度状态';
  button.addEventListener('click', async () => {
    const run = { id: account.id, session: state.csrf, busy: true, message: '正在测试心跳…' };
    heartbeatTest = run;
    renderAccounts(openAccount);
    try {
      const result = await probe(account);
      run.message = `手动测试：${result.message || (result.healthy ? '正常' : '失败')}（${result.elapsedMs ?? '—'} ms）`;
    } catch (error) {
      run.message = `手动测试：${error.message}`;
    } finally {
      run.time = new Date().toLocaleTimeString();
      run.busy = false;
      if (state.csrf === run.session) renderAccounts(openAccount);
    }
  });
  actions.append(button);
}

async function openAccountLog(account) {
  if (!account.jobId) return;
  const known = state.jobs.find(job => job.id === account.jobId);
  if (known) return showJobHistory(known);
  try { showJobHistory(await api(`/jobs/${account.jobId}`)); } catch (error) { showError(error.message); }
}

function syncGroupOptions() {
  const filter = $('account-group-filter');
  const previousFilter = state.accountGroup;
  filter.replaceChildren(new Option('全部分组', 'all'), ...state.groups.map(group => new Option(group, group)));
  if (state.capy2api) filter.add(new Option('直连账号', directPool));
  filter.value = state.groups.includes(previousFilter) || previousFilter === directPool ? previousFilter : 'all';
  state.accountGroup = filter.value;
  const move = $('accounts-move-group');
  const previousMove = move.value;
  move.replaceChildren(...state.groups.map(group => new Option(group, group)));
  move.value = state.groups.includes(previousMove) ? previousMove : state.defaultGroup;
}

async function showFailures(account) {
  const { failures, recent = [] } = await api(`/accounts/${encodeURIComponent(account.id)}/failures`);
  $('account-failure-summary').textContent = `${account.email || account.name} · 累计失败 ${formatCount(failures)} 次，显示最近 ${recent.length} 次`;
  const list = $('account-failure-list');
  list.replaceChildren();
  for (const failure of recent) {
    const item = document.createElement('li');
    rowText(item, `${failure.status} · ${failure.reason}`,
      `${formatDate(failure.at)} · ${failure.model || '未知模型'} · ${formatCount(failure.durationMs)} ms`);
    list.append(item);
  }
  $('account-failure-dialog').showModal();
}

function renderTotals(element, usage) {
  const { inputTokens = 0, outputTokens = 0, cachedInputTokens = 0 } = usage;
  const label = format => `输入 ${format(inputTokens)} · 输出 ${format(outputTokens)} · 缓存 ${format(cachedInputTokens)} · 总量 ${format(inputTokens + outputTokens)}`;
  element.textContent = label(value => formatTokens(value, 1000));
  element.title = `${label(formatCount)}（总量为输入加输出，缓存已包含在输入中）`;
}

function renderAccountUsage(cell, account) {
  const usage = account.usage || {};
  const detail = document.createElement('div');
  detail.className = 'account-usage';
  renderTotals(detail, usage);
  if (usage.failures) {
    action(detail, `失败 ${formatCount(usage.failures)} 次 · 查看详情`, () => showFailures(account), true);
  } else {
    detail.append(' · 失败 0 次');
  }
  cell.append(detail);
}

function renderUsageSummary(accounts) {
  const summary = $('accounts-usage');
  summary.hidden = !accounts.length;
  const totals = { inputTokens: 0, outputTokens: 0, cachedInputTokens: 0, failures: 0 };
  for (const account of accounts) {
    for (const key of Object.keys(totals)) totals[key] += account.usage?.[key] ?? 0;
  }
  renderTotals(summary, totals);
  summary.prepend(state.capy2api ? '当前分组账号累计（token） · ' : '当前列表累计（token） · ');
  summary.append(` · 失败 ${formatCount(totals.failures)} 次`);
}

export function renderAccounts(openAccount) {
  syncGroupOptions();
  const count = accounts().length;
  const visibleAccounts = filteredAccounts();
  renderUsageSummary(visibleAccounts.filter(a => !a.direct));
  $('accounts-summary').textContent = count ? `共 ${count} 个账号，当前显示 ${visibleAccounts.length} 个` : '';
  $('accounts-empty').hidden = Boolean(count);
  $('accounts-filter-empty').hidden = !count || Boolean(visibleAccounts.length);
  const test = heartbeatTest?.session === state.csrf ? heartbeatTest : null;
  // Cooldown expiry and manual probe results can change independent of the API snapshot.
  const extra = account => [accountStatus(account).key, state.defaultGroup, test?.busy,
    test?.id === account.id ? [test.message, test.time] : null];
  syncRows($('accounts-body'), visibleAccounts, extra, (row, account) => {
    addBatchCheckbox(row, 'accounts', account);
    if (account.direct) {
      const info = row.insertCell();
      rowText(info, account.name, `${account.email || account.uid} · 直连 · ${account.has_api_key ? 'SSE' : '轮询'}`);
      const detail = document.createElement('div');
      detail.className = 'row-detail';
      detail.textContent = `${account.device_id ? account.device_online ? '设备在线' : '设备未确认在线' : '未绑定设备'} · ${account.requests || 0} 次请求`;
      detail.title = `会话 ${account.session_id || '—'} · 组织 ${(account.org_ids || []).join(', ')} · 设备 ${account.device_id || '—'} · P50/P95 ${Math.round(account.p50_ms || 0)}/${Math.round(account.p95_ms || 0)} ms`;
      info.append(detail);
      const cell = row.insertCell();
      renderAccountStatus(cell, account, accountStatus(account));
      row.insertCell().textContent = `${account.active ?? 0} / ${account.maxConcurrency || '∞'}`;
      const actions = row.insertCell();
      actions.className = 'actions';
      const run = async operation => {
        const result = await directAction(account.uid, operation);
        if (operation === 'device/enroll') toast(result.note || '设备已登记');
        await refresh();
      };
      heartbeatAction(actions, cell, account, openAccount);
      action(actions, '生成直连池密钥', () => openKey(directPool));
      action(actions, '注册设备', () => confirm('为该直连账号登记新设备？') && run('device/enroll'));
      action(actions, '重新登录', () => openDirect(account.email));
      action(actions, account.enabled ? '停用' : '启用', () => run(account.enabled ? 'disable' : 'enable'));
      action(actions, '删除', () => confirm(`删除本地直连账号「${account.name}」？`) && run('remove'), true);
      return;
    }
    const saved = account.passwordSaved ? '已保存密码' : account.mailboxSaved ? '已保存凭据' : '';
    const emailCell = row.insertCell();
    rowText(emailCell, account.name || account.email || account.id, `${account.email} · 分组 ${account.group || state.defaultGroup}${saved ? ' · ' + saved : ''}`);
    renderAccountUsage(emailCell, account);
    if (account.jobId && account.lastLog) {
      const log = document.createElement('button');
      log.type = 'button';
      log.className = 'text-button account-log-preview';
      log.title = account.lastLog;
      log.textContent = `日志：${account.lastLog}`;
      log.addEventListener('click', () => openAccountLog(account));
      emailCell.append(log);
    }
    const cell = row.insertCell();
    const current = accountStatus(account);
    renderAccountStatus(cell, account, current);
    row.insertCell().textContent = `${account.active ?? 0} / ${account.maxConcurrency || '∞'}`;
    const actions = row.insertCell();
    actions.className = 'actions';
    const manageable = !['logging', 'failed', 'cancelled'].includes(current.key);
    if (manageable) action(actions, '生成密钥', () => openKey(account.id));
    if (current.key === 'logging') {
      const pending = document.createElement('span');
      pending.className = 'muted';
      pending.textContent = '登录处理中';
      actions.append(pending);
    } else {
      action(actions, '重新登录', () => openAccount(account.id));
    }
    if (manageable) heartbeatAction(actions, cell, account, openAccount);
    if (manageable) toggleAction(actions, 'accounts', account);
  });
  renderBatchControls('accounts');
}

$('test-all').addEventListener('click', async () => {
  const button = $('test-all');
  const session = state.csrf;
  const rows = filteredAccounts().filter(a => a.direct || a.enabled);
  if (!rows.length) return toast('没有可测试的账号');
  if (!confirm(`依次检查 ${rows.length} 个账号？直连账号测试会尝试补全设备与上游 API Key。`)) return;
  button.disabled = true;
  try {
    let ok = 0;
    for (const [i, row] of rows.entries()) {
      if (session !== state.csrf) return;
      button.textContent = `测试 ${i + 1} / ${rows.length}`;
      try { if ((await probe(row)).healthy) ok++; } catch (error) { showError(error.message); }
    }
    toast(`正常 ${ok} 个，失败 ${rows.length - ok} 个`);
    await refresh();
  } finally { button.disabled = false; button.textContent = '测试可见账号'; }
});
