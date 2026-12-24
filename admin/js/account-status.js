import { state } from './state.js';
import { status } from './ui.js';

export function accountStatus(account) {
  const detail = account.loginError || account.error || '';
  if (account.loginStatus === 'failed') return { key: 'failed', label: '登录失败', style: 'off', detail };
  if (account.loginStatus === 'cancelled') return { key: 'cancelled', label: '登录已取消', style: 'off', detail };
  if (account.loginStatus === 'logging') return { key: 'logging', label: '登录中', style: 'wait', detail };
  if (!account.enabled) return { key: 'disabled', label: '已停用', style: 'off', detail };
  if (account.heartbeat === 'unhealthy') return { key: 'unhealthy', label: '心跳异常', style: 'wait', detail };
  if (account.cooldownUntil > Date.now()) return { key: 'cooldown', label: '冷却中', style: 'wait', detail };
  if (account.dormant) return { key: 'dormant', label: '休眠', style: 'wait', detail };
  if (account.cold) return { key: 'cold', label: '冷池待命', style: 'wait', detail };
  if (account.ready) return { key: 'ready', label: '可用', style: '', detail };
  if (account.heartbeat === 'checking') return { key: 'starting', label: '等待心跳', style: 'wait', detail };
  return { key: 'starting', label: account.error ? '连接中' : '启动中', style: 'wait', detail };
}

export function filteredAccounts() {
  return state.accounts.filter((account) =>
    (state.accountFilter === 'all' || accountStatus(account).key === state.accountFilter) &&
    (state.accountGroup === 'all' || (account.group || 'default') === state.accountGroup));
}

export function renderAccountStatus(cell, account, current) {
  status(cell, current.label, current.style);
  const score = account.failScore > 0 ? `失败评分 ${account.failScore}（每 10 分钟 -1）` : '';
  const detail = [current.detail, score].filter(Boolean).join(' · ');
  if (detail) {
    const line = document.createElement('div');
    line.className = 'row-detail';
    line.textContent = detail;
    cell.append(line);
  }
  cell.title = [detail, account.heartbeatCheckedAt && `最近探测：${new Date(account.heartbeatCheckedAt).toLocaleString()}`].filter(Boolean).join('\n');
}
