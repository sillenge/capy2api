export const $ = (id) => document.getElementById(id);
let toastTimer;
export function toast(message) {
  $('toast').textContent = message;
  $('toast').hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { $('toast').hidden = true; }, 3000);
}

export function rowText(cell, primary, secondary) {
  const main = document.createElement('div');
  main.className = 'row-name';
  main.textContent = primary;
  cell.append(main);
  if (secondary) {
    const detail = document.createElement('div');
    detail.className = 'row-detail';
    detail.textContent = secondary;
    detail.title = secondary;
    cell.append(detail);
  }
}

export function status(cell, label, style = '') {
  const badge = document.createElement('span');
  badge.className = `status ${style}`;
  badge.textContent = label;
  cell.append(badge);
}

export function action(cell, label, handler, danger = false) {
  const button = document.createElement('button');
  button.type = 'button';
  button.className = `text-button${danger ? ' danger' : ''}`;
  button.textContent = label;
  button.addEventListener('click', async () => {
    button.disabled = true;
    try { await handler(); }
    catch (error) { showError(error.message); }
    finally { button.disabled = false; }
  });
  cell.append(button);
}

export function showError(message) {
  $('page-error').textContent = message;
  $('page-error').hidden = false;
}

export function formatDate(value) {
  if (!value) return '—';
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? '—' : date.toLocaleString();
}

export async function copy(value, fallback) {
  try {
    await navigator.clipboard.writeText(value);
    return true;
  } catch {
    const target = fallback || document.createElement('textarea');
    if (!fallback) {
      target.value = value;
      const parent = document.querySelector('dialog[open]') || document.body;
      parent.append(target);
    }
    target.focus();
    target.select();
    const copied = document.execCommand('copy');
    if (!fallback) target.remove();
    return copied;
  }
}

export function formatCount(value) {
  return value == null ? '—' : new Intl.NumberFormat().format(value);
}

export function formatTokens(count, threshold = 100000) {
  if (count >= 1e9) return `${(count / 1e9).toFixed(1)}B`;
  if (count >= 1e6) return `${(count / 1e6).toFixed(1)}M`;
  return count >= threshold ? `${(count / 1000).toFixed(1)}k` : formatCount(count);
}
