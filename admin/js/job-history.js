import { $ } from './ui.js';
import { terminalJobStates, jobKind, jobProgressText, renderMailScan, renderLoginTimeline, renderBrowserLog } from './job-progress.js';
import { api } from './api.js';
import { refresh } from './overview.js';

let historyJobId = null;
let historyPollTimer;
export function showJobHistory(job) {
  historyJobId = job.id;
  const hasBrowserLog = item => item.method === 'browser-test' || Boolean(item.signup && item.mode);
  $('job-history-browser').hidden = !hasBrowserLog(job);
  $('job-history-browser').open = false;
  $('job-history-log').textContent = '';
  $('browser-test-cancel').hidden = job.method !== 'browser-test' || terminalJobStates.includes(job.state);
  $('job-history-account').textContent = `${job.email || job.name} · ${jobKind(job)}`;
  $('job-history-status').textContent = jobProgressText(job);
  $('job-history-error').textContent = '';
  renderMailScan($('job-history-mail-scan'), job.mailScan);
  renderLoginTimeline($('job-history-steps'), []);
  $('job-history-dialog').showModal();
  async function poll() {
    try {
      const updated = await api(`/jobs/${job.id}`);
      if (historyJobId !== job.id || !$('job-history-dialog').open) return;
      $('job-history-status').textContent = jobProgressText(updated);
      renderMailScan($('job-history-mail-scan'), updated.mailScan);
      renderLoginTimeline($('job-history-steps'), updated.history);
      if (hasBrowserLog(updated)) renderBrowserLog($('job-history-log'), updated);
      if (!terminalJobStates.includes(updated.state)) historyPollTimer = setTimeout(poll, 1500);
      else { $('browser-test-cancel').hidden = true; refresh(); }
    } catch (error) {
      if (historyJobId === job.id && $('job-history-dialog').open) $('job-history-error').textContent = error.message;
    }
  }
  poll();
}
$('job-history-dialog').addEventListener('close', () => {
  clearTimeout(historyPollTimer);
  historyJobId = null;
});
$('browser-test-cancel').addEventListener('click', async () => {
  const id = historyJobId;
  if (!id) return;
  $('browser-test-cancel').disabled = true;
  try { await api(`/jobs/${id}/cancel`, {}); await refresh(); }
  catch (error) { if (historyJobId === id) $('job-history-error').textContent = error.message; }
  finally { $('browser-test-cancel').disabled = false; }
});
