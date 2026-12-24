import { $, formatCount, formatDate, formatTokens, rowText, action, showError, syncRows } from './ui.js';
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
  button.disabled = Boolean(test?.busy) || !account.enabled || (!account.ready && account.heartbeat !== 'checking');
  button.textContent = current && test.busy ? '测试中…' : '心跳测试';
  button.title = '立即检查账号会话，不影响定时心跳和失败评分';
  button.addEventListener('click', async () => {
    const run = { id: account.id, session: state.csrf, busy: true, message: '正在测试心跳…' };
    heartbeatTest = run;
    renderAccounts(openAccount);
    try {
      const result = await api(`/accounts/${account.id}/heartbeat`, {});
      run.message = `手动测试：${result.healthy ? '正常' : result.message}（${result.elapsedMs} ms）`;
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
  filter.value = state.groups.includes(previousFilter) ? previousFilter : 'all';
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
  summary.prepend('当前列表累计（token） · ');
  summary.append(` · 失败 ${formatCount(totals.failures)} 次`);
}

export function renderAccounts(openAccount) {
  syncGroupOptions();
  const visibleAccounts = filteredAccounts();
  renderUsageSummary(visibleAccounts);
  $('accounts-summary').textContent = state.accounts.length ? `共 ${state.accounts.length} 个账号，当前显示 ${visibleAccounts.length} 个` : '';
  $('accounts-empty').hidden = Boolean(state.accounts.length);
  $('accounts-filter-empty').hidden = !state.accounts.length || Boolean(visibleAccounts.length);
  const test = heartbeatTest?.session === state.csrf ? heartbeatTest : null;
  // Cooldown expiry and manual probe results can change independent of the API snapshot.
  const extra = account => [accountStatus(account).key, state.defaultGroup, test?.busy,
    test?.id === account.id ? [test.message, test.time] : null];
  syncRows($('accounts-body'), visibleAccounts, extra, (row, account) => {
    addBatchCheckbox(row, 'accounts', account);
    const saved = account.passwordSaved ? '已保存密码' : account.mailboxSaved ? '已保存凭据' : '';
    const emailCell = row.insertCell();
    rowText(emailCell, account.name, `${account.email} · 分组 ${account.group || state.defaultGroup}${saved ? ' · ' + saved : ''}`);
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
    row.insertCell().textContent = `${account.active} / ${account.maxConcurrency}`;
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
