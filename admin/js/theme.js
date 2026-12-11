const themeStorageKey = 'capy-admin-theme';
function setTheme(theme, persist = false) {
  document.documentElement.dataset.theme = theme;
  for (const button of document.querySelectorAll('[data-theme-toggle]')) {
    const nextLabel = theme === 'dark' ? '日间模式' : '夜间模式';
    const accessibleLabel = `切换到${nextLabel}`;
    button.setAttribute('aria-label', accessibleLabel);
    button.title = accessibleLabel;
    button.querySelector('[data-theme-label]').textContent = nextLabel;
  }
  if (persist) {
    try { localStorage.setItem(themeStorageKey, theme); } catch { /* Storage may be disabled by the browser. */ }
  }
}

let initialTheme = '';
try { initialTheme = localStorage.getItem(themeStorageKey) || ''; } catch { /* Use the system preference when storage is unavailable. */ }
if (initialTheme !== 'dark' && initialTheme !== 'light') {
  initialTheme = window.matchMedia?.('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
}
setTheme(initialTheme);
for (const button of document.querySelectorAll('[data-theme-toggle]')) {
  button.addEventListener('click', () => setTheme(document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark', true));
}
