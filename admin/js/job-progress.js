import { status } from './ui.js';

export const terminalJobStates = ['complete', 'failed', 'cancelled'];
export const progressStatus = {
  running: ['进行中', 'wait'], waiting: ['等待中', 'wait'], done: ['完成', 'on'],
  warning: ['需留意', 'wait'], failed: ['失败', 'off'], cancelled: ['已取消', 'off'],
};

function mailboxScanSummary(scan) {
  if (!scan) return '';
  const buckets = [['wrongRecipient', '收件人不符'], ['stale', '日期不符'], ['tooLarge', '邮件过大'],
    ['notVerification', '不是验证邮件'], ['noCode', '未识别出验证码或二维码'], ['readErrors', '读取或解析错误']];
  const details = buckets.filter(([key]) => scan[key] > 0).map(([key, label]) => `${label} ${scan[key]}`);
  return `已检查 ${scan.seen} 封新邮件${details.length ? ' · ' + details.join('；') : ''}`;
}

export function renderMailScan(element, scan) {
  element.textContent = mailboxScanSummary(scan);
  element.hidden = !scan;
}

export function jobKind(job) {
  if (job.method === 'browser-test') return `${job.browserSignup ? '官网注册测试' : '本地分步演示'} · ${browserModeLabel(job)}`;
  const kind = job.signup ? '注册新账号' : job.method === 'cookie' ? '导入会话' : '登录已有账号';
  if (job.signup && (job.mode === 'cli' || job.mode === 'window')) return `${kind} · ${browserModeLabel(job)}`;
  return kind;
}

export function jobDetail(job) {
  if (job.method === 'browser-test') return job.progress.detail;
  return job.state === 'complete' ? '可以生成访问密钥' : job.progress.detail;
}

export function jobProgressText(job) {
  if (!job.progress?.label) return job.message;
  const [label] = progressStatus[job.progress.status] || [];
  const stage = job.state === 'complete' && job.signup ? '注册成功，账号已入池' : job.progress.label;
  return [label, stage, jobDetail(job)].filter(Boolean).join(' · ');
}

export function renderLoginTimeline(target, history) {
  target.replaceChildren();
  for (const step of history || []) {
    const line = document.createElement('li');
    const heading = document.createElement('div');
    const time = document.createElement('time');
    time.dateTime = step.at;
    time.textContent = new Date(step.at).toLocaleTimeString('zh-CN', { hour12: false });
    heading.append(time);
    const [label, style] = progressStatus[step.status] || [];
    if (label) status(heading, label, style);
    heading.append(document.createTextNode(step.label));
    line.append(heading);
    if (step.detail) {
      const detail = document.createElement('div');
      detail.className = 'muted';
      detail.textContent = step.detail;
      line.append(detail);
    }
    target.append(line);
  }
}

export function browserModeLabel(job) {
  return job.mode === 'window' ? '可视化窗口' : '命令行模式';
}

export function renderBrowserLog(target, job) {
  const text = job?.browserLog?.join('\n') || (job ? job.message : '等待启动测试…');
  if (target.textContent === text) return;
  const follow = target.scrollHeight - target.scrollTop - target.clientHeight < 24;
  target.textContent = text;
  if (follow) target.scrollTop = target.scrollHeight;
}
