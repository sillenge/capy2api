import { state } from './state.js';

let onExpired;
export function onSessionExpired(handler) { onExpired = handler; }

function request(route, data, signal) {
  return fetch(`/admin/api${route}`, {
    method: data === undefined ? 'GET' : 'POST', credentials: 'same-origin', signal,
    headers: { 'content-type': 'application/json', 'x-capy-admin': '1', 'x-csrf-token': state.csrf },
    body: data === undefined ? undefined : JSON.stringify(data),
  });
}

export async function api(route, data) {
  const response = await request(route, data);
  const result = await response.json();
  if (!response.ok) {
    if (response.status === 401 && !['/login', '/setup'].includes(route)) onExpired();
    throw new Error(result.error?.message || result.error || '请求失败，请重试');
  }
  return result;
}

export async function streamMailbox(payload, signal, onEvent) {
  const response = await request('/mailbox-test', payload, signal);
  if (response.status === 401 && !signal.aborted) { onExpired(); return; }
  if (!response.ok) {
    const result = await response.json();
    const error = new Error(result.error || '无法启动邮箱测试');
    error.status = response.status;
    throw error;
  }
  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let pending = '';
  let finished = false;
  try {
    while (!signal.aborted) {
      const { done, value } = await reader.read();
      if (done || signal.aborted) break;
      pending += decoder.decode(value, { stream: true });
      const lines = pending.split('\n');
      pending = lines.pop();
      for (const line of lines) {
        const update = JSON.parse(line);
        onEvent(update);
        if (update.type === 'complete' || update.type === 'error') finished = true;
      }
    }
    if (!finished && !signal.aborted) throw new Error('进度连接已断开，请检查网络或反向代理超时设置');
  } finally {
    reader.releaseLock();
  }
}
