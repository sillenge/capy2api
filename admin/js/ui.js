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

const countFormat = new Intl.NumberFormat();
export function formatCount(value) {
  return value == null ? '—' : countFormat.format(value);
}

export function formatTokens(count, threshold = 100000) {
  if (count >= 1e9) return `${(count / 1e9).toFixed(1)}B`;
  if (count >= 1e6) return `${(count / 1e6).toFixed(1)}M`;
  return count >= threshold ? `${(count / 1000).toFixed(1)}k` : formatCount(count);
}

// Overview refreshes every five seconds. Keep unchanged rows (and their focus,
// selection and handlers) in place; never attach snapshot data to the DOM.
const rowVersions = new WeakMap();
export function syncRows(body, records, extra, render) {
  const previous = new Map(Array.from(body.rows, row => [rowVersions.get(row)?.id, row]));
  let cursor = body.firstElementChild;
  for (const record of records) {
    const version = JSON.stringify([record, extra(record)]);
    let row = previous.get(record.id);
    if (!row || rowVersions.get(row).version !== version) {
      const next = document.createElement('tr');
      render(next, record);
      rowVersions.set(next, { id: record.id, version });
      if (row) {
        if (cursor === row) cursor = next;
        row.replaceWith(next);
      }
      row = next;
    }
    if (row !== cursor) body.insertBefore(row, cursor);
    else cursor = cursor.nextElementSibling;
    previous.delete(record.id);
  }
  for (const row of previous.values()) row.remove();
}
