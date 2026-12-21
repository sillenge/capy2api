import { $, rowText, status, action } from './ui.js';
import { state } from './state.js';
import { jobKind, terminalJobStates, progressStatus, jobDetail, renderMailScan } from './job-progress.js';
import { showJobHistory } from './job-history.js';
import { continueJob } from './account-editor.js';
import { api } from './api.js';
import { refresh } from './overview.js';

function poolThreads(pool) {
  return (pool?.threads || []).filter(thread => !terminalJobStates.includes(thread.state) && thread.state !== 'queued');
}

function derivedPool(kind) {
  const limit = kind === 'registration'
    ? (state.settings?.registrationConcurrency ?? 1)
    : (state.settings?.loginConcurrency ?? 5);
  const threads = state.jobs
    .filter(job => !terminalJobStates.includes(job.state) && job.state !== 'queued' && job.method !== 'browser-test' &&
      (job.pool || (job.signup ? 'registration' : 'login')) === kind)
    .map(job => ({ id: job.id, email: job.email, name: job.name, state: job.state, message: job.message, progress: job.progress }));
  const queued = state.jobs.filter(job => job.state === 'queued' && job.method !== 'browser-test' &&
    (job.pool || (job.signup ? 'registration' : 'login')) === kind).length;
  return { limit, running: threads.length, queued, threads };
}

export function renderPools() {
  const body = $('pools-body');
  const pools = state.pools || { registration: derivedPool('registration'), login: derivedPool('login') };
  const registration = pools.registration || derivedPool('registration');
  const login = pools.login || derivedPool('login');
  const total = (registration.running || 0) + (login.running || 0);
  $('pools-panel').hidden = !total && !(registration.queued || login.queued);
  if ($('pools-panel').hidden) return;
  $('pools-summary').textContent = `运行中的线程 ${total} 个（等待中的线程不计入运行）`;
  body.replaceChildren();
  for (const [kind, title, pool] of [['registration', '注册池', registration], ['login', '登录池', login]]) {
    const section = document.createElement('div');
    section.className = 'pool-preview';
    section.dataset.pool = kind;
    const heading = document.createElement('h3');
    heading.textContent = `${title} · 运行 ${pool.running || 0}/${pool.limit ?? '-'} · 等待 ${pool.queued || 0}`;
    section.append(heading);
    const threads = poolThreads(pool);
    if (!threads.length) {
      const empty = document.createElement('p');
      empty.className = 'muted';
      empty.textContent = '当前没有运行中的线程。';
      section.append(empty);
    } else {
      const list = document.createElement('ol');
      list.className = 'pool-threads';
      for (const thread of threads) {
        const item = document.createElement('li');
        const [label] = progressStatus[thread.progress?.status] || [];
        const stage = thread.progress?.label || thread.message || thread.state;
        const detail = thread.progress?.detail ? ` · ${thread.progress.detail}` : '';
        item.textContent = `${thread.email || thread.name || thread.id} · ${label ? label + ' · ' : ''}${stage}${detail}`;
        list.append(item);
      }
      section.append(list);
    }
    body.append(section);
  }
}

export function renderJobs() {
  renderPools();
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
