import { $ } from '../ui.js';

function mountMailbox(container, bulk = false) {
  container.append($('mailbox-template').content.cloneNode(true));
  for (const field of container.querySelectorAll('[data-field]')) field.id = `${container.id}-${field.dataset.field}`;
  if (bulk) {
    for (const element of container.querySelectorAll('[data-single]')) element.hidden = true;
  }
}
export const accountMailbox = 'mailbox-fields';
export const importMailbox = 'import-mailbox-fields';
export const testMailbox = 'mailbox-test-fields';
mountMailbox($(accountMailbox));
mountMailbox($(importMailbox), true);
mountMailbox($(testMailbox));
$(testMailbox).querySelector('[data-save-hint]').hidden = true;
export function mailboxField(name, container) { return $(`${container}-${name}`); }
function mailboxValue(name, container) {
  const field = mailboxField(name, container);
  return field.disabled ? field.defaultValue : field.value;
}

export function mailboxInput(container) {
  const fields = ['provider', 'host', 'port', 'folders'];
  if (container !== importMailbox) {
    fields.push('user', 'auth');
    fields.push(...(mailboxField('auth', container).value === 'oauth2' ? ['clientId', 'refreshToken', 'clientSecret', 'tenant'] : ['password']));
  }
  return Object.fromEntries(fields.map((name) => [name, mailboxValue(name, container)]));
}

export function clearMailboxSecrets(container = accountMailbox) {
  for (const name of ['password', 'refreshToken', 'clientSecret']) mailboxField(name, container).value = '';
}

export function updateMailboxFields(container, active) {
  const oauth = mailboxField('auth', container).value === 'oauth2';
  $(container).querySelector('[data-password]').hidden = oauth;
  $(container).querySelector('[data-oauth]').hidden = !oauth;
  $(container).querySelector('[data-tenant]').hidden = !oauth;
  mailboxField('password', container).required = active && !oauth;
  mailboxField('clientId', container).required = active && oauth;
  mailboxField('refreshToken', container).required = active && oauth;
}

export function updateMailbox(autoSelect = false) {
  const settings = $(accountMailbox).querySelector('[data-imap-settings]');
  const hide = $('account-intent').value === 'signup' && mailboxField('provider', accountMailbox).value !== 'custom';
  const changed = settings.hidden !== hide;
  settings.hidden = hide;
  for (const field of settings.querySelectorAll('input')) field.disabled = hide;
  if (autoSelect || (changed && mailboxField('user', accountMailbox).value)) selectMailboxAuth(accountMailbox, $('account-email'));
  const active = $('account-intent').value !== 'cookie' && $('login-method').value === 'mailbox';
  updateMailboxFields(accountMailbox, active);
}

export function selectMailboxAuth(container, emailField) {
  const provider = mailboxField('provider', container).value;
  const address = mailboxValue('user', container).trim() || emailField.value.trim();
  const outlook = provider === 'outlook' || (provider === 'auto' && /@(outlook|hotmail|live|msn)\.com$/i.test(address));
  mailboxField('auth', container).value = outlook ? 'oauth2' : 'password';
}

export function updateMailboxProvider() {
  updateMailbox(true);
}

function bindMailboxFields(container, emailField, update, auto) {
  for (const field of [mailboxField('provider', container), mailboxField('user', container), emailField]) {
    field.addEventListener('change', auto);
  }
  mailboxField('auth', container).addEventListener('change', () => {
    if (mailboxField('auth', container).value === 'oauth2') mailboxField('provider', container).value = 'outlook';
    update();
  });
}
bindMailboxFields(accountMailbox, $('account-email'), updateMailbox, updateMailboxProvider);
bindMailboxFields(testMailbox, $('mailbox-test-email'), () => updateMailboxFields(testMailbox, true), () => {
  selectMailboxAuth(testMailbox, $('mailbox-test-email'));
  updateMailboxFields(testMailbox, true);
});
