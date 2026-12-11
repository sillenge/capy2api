import { $ } from './ui.js';
import { api } from './api.js';
import { terminalJobStates, browserModeLabel, jobProgressText, renderBrowserLog } from './job-progress.js';
import { state } from './state.js';
import { syncBrowserMailboxes, browserMailboxEmails, clearBrowserAccount } from './registration-account.js';
import { refresh } from './overview.js';
import { showJobHistory } from './job-history.js';
import { mailIndexes } from './mailbox/profiles.js';

let browserWatch = null;
let mailNotice = null;
function showInboxCode(job) {
  if (!job.browserMailReady || mailNotice?.jobId === job.id) return;
  const request = { jobId: job.id };
  mailNotice = request;
  const notice = $('browser-mail-notice');
  api(`/jobs/${job.id}/mail-code`).then(({ code }) => {
    if (mailNotice !== request || !/^[0-9]{6}$/.test(code)) return;
    notice.textContent = `邮箱取码 · 最新验证码：${code}（仅显示，未提交）`;
    notice.hidden = false;
  }).catch(error => {
    if (mailNotice !== request) return;
    notice.textContent = `无法显示邮箱验证码：${error.message}。仍可手动回复六位测试数字。`;
    notice.hidden = false;
  });
}

function showBrowserCode(show) {
  $('browser-code-form').hidden = !show;
  if (!show) {
    mailNotice = null;
    $('browser-mail-notice').textContent = '';
    $('browser-mail-notice').hidden = true;
    $('browser-code').value = '';
    $('browser-code-error').textContent = '';
  }
}
$('browser-code-form').addEventListener('submit', async event => {
  event.preventDefault();
  const watch = browserWatch;
  if (!watch?.job.browserSignup || watch.job.state !== 'code') return;
  $('browser-code-send').disabled = true;
  try {
    const job = await api(`/jobs/${watch.job.id}/code`, { code: $('browser-code').value });
    if (browserWatch === watch) {
      watch.job = job;
      showBrowserCode(false);
    }
  } catch (error) {
    if (browserWatch === watch) $('browser-code-error').textContent = error.message;
  } finally { $('browser-code-send').disabled = false; }
});

function renderBrowserTest(job) {
  const waiting = job?.browserSignup && job.state === 'code';
  showBrowserCode(waiting);
  if (waiting) showInboxCode(job);
  const running = job && !terminalJobStates.includes(job.state);
  $('browser-test-fields').disabled = !state.browserTest || Boolean(running);
  $('browser-test-stop').hidden = !running;
  $('browser-test-history').hidden = !job;
  $('browser-test-status').classList.toggle('failed', job?.state === 'failed');
  $('browser-test-status').textContent = job ? `${browserModeLabel(job)} · ${job.name} · ${jobProgressText(job)}` : '';
  renderBrowserLog($('browser-test-log'), job);
}

export function stopBrowserWatch() {
  showBrowserCode(false);
  clearTimeout(browserWatch?.timer);
  browserWatch = null;
}

export function syncBrowserTest() {
  syncBrowserMailboxes();
  $('browser-test-disabled').hidden = state.browserTest;
  $('browser-mode-window').disabled = !state.browserWindow;
  if (!state.browserWindow) $('browser-mode-cli').checked = true;
  $('browser-window-hint').textContent = state.browserTest && !state.browserWindow
    ? '未检测到图形桌面，请从服务主机的桌面终端启动服务。'
    : '在服务主机的 Ant Browser 窗口中查看测试过程。';
  const job = state.jobs.findLast(item => item.method === 'browser-test' && (item.preview || item.browserSignup));
  if (browserWatch && (browserWatch.job.id === job?.id || !terminalJobStates.includes(browserWatch.job.state))) return;
  stopBrowserWatch();
  renderBrowserTest(job);
  if (!job) return;
  const watch = { job };
  browserWatch = watch;
  async function poll() {
    try {
      const previous = watch.job;
      const updated = await api(`/jobs/${job.id}`);
      if (browserWatch !== watch) return;
      // A successful reply may have advanced the job while this poll was in flight.
      if (watch.job !== previous && updated.state === 'code') {
        watch.timer = setTimeout(poll, 400);
        return;
      }
      watch.job = updated;
      renderBrowserTest(updated);
      if (terminalJobStates.includes(updated.state)) {
        if (!terminalJobStates.includes(job.state)) refresh();
        return;
      }
      watch.timer = setTimeout(poll, 400);
    } catch (error) {
      if (browserWatch !== watch) return;
      $('browser-test-status').textContent = `读取测试日志失败：${error.message}`;
      stopBrowserWatch(); // Retry from the next overview if the job still exists.
    }
  }
  poll();
}
$('browser-test-history').addEventListener('click', () => {
  if (browserWatch) showJobHistory(browserWatch.job);
});
$('browser-test-stop').addEventListener('click', async () => {
  const watch = browserWatch;
  if (!watch) return;
  $('browser-test-stop').disabled = true;
  try { await api(`/jobs/${watch.job.id}/cancel`, {}); }
  catch (error) { if (watch === browserWatch) $('browser-test-error').textContent = error.message; }
  finally { $('browser-test-stop').disabled = false; }
});

async function startBrowserTest(target) {
  const error = $('browser-test-error');
  $('browser-test-fields').disabled = true;
  error.textContent = '';
  try {
    const input = { target, mode: $('browser-test-form').elements.mode.value };
    if (target === 'signup') {
      const email = $('browser-account-source').value;
      if ($('browser-signup-submit').disabled || !browserMailboxEmails().includes(email)) {
        throw new Error('请重新选择并确认测试邮箱');
      }
      const box = [...mailIndexes.values()].find(box => box.inboxId && !box.failure && box.user === email);
      if (!box) throw new Error('所选邮箱未连接，请重新授权');
      input.email = email;
      input.inboxId = box.inboxId;
      input.signupPassword = $('browser-account-password').value;
    }
    const job = await api('/browser-test', input);
    if (target === 'signup') clearBrowserAccount();
    state.jobs.push(job);
    if (state.tab === 'registration' && state.csrf) syncBrowserTest();
    refresh();
  } catch (err) { error.textContent = err.message; }
  finally { renderBrowserTest(browserWatch?.job); }
}

// Pressing Enter in the mode selector must not submit a real registration.
$('browser-signup-submit').addEventListener('click', () => {
  startBrowserTest('signup');
});
$('browser-test-form').addEventListener('submit', (event) => {
  event.preventDefault();
  startBrowserTest('preview');
});
