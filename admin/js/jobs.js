import { $, rowText, status, action } from './ui.js';
import { state } from './state.js';
import { jobKind, terminalJobStates, progressStatus, jobDetail, renderMailScan } from './job-progress.js';
import { showJobHistory } from './job-history.js';
import { continueJob } from './account-editor.js';
import { api } from './api.js';
import { refresh } from './overview.js';

export function renderJobs() {
  $('jobs-panel').hidden = !state.jobs.length;
  $('jobs-body').replaceChildren();
  for (const job of [...state.jobs].reverse()) {
    const row = $('jobs-body').insertRow();
    rowText(row.insertCell(), job.email || job.name, jobKind(job));
    const finished = terminalJobStates.includes(job.state);
    const progressCell = row.insertCell();
    if (job.progress?.label) {
      const [label, style] = progressStatus[job.progress.status] || [];
      if (label) status(progressCell, label, style);
      const stage = job.state === 'complete' && job.signup ? '注册成功，账号已入池' : job.progress.label;
      rowText(progressCell, stage, jobDetail(job));
      if (job.mailScan && (job.progress.stage === 'mail_wait' || job.state === 'code')) {
        const scan = document.createElement('p');
        scan.className = 'muted job-mail-scan';
        renderMailScan(scan, job.mailScan);
        progressCell.append(scan);
      }
    } else rowText(progressCell, job.message);
    const actions = row.insertCell();
    actions.className = 'actions';
    action(actions, '进度详情', () => showJobHistory(job));
    if (!finished) {
      if (job.state === 'code' || job.state === 'profile') action(actions, job.state === 'code' ? '填写验证码' : '补填注册资料', () => continueJob(job));
      action(actions, '取消', async () => { await api(`/jobs/${job.id}/cancel`, {}); await refresh(); }, true);
    }
  }
}
