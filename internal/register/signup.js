function signupStep({ step, site, bootstrap, account, code }) {
  if (location.href === bootstrap) return 'wait';
  const navigation = performance.getEntriesByType('navigation')[0];
  if (document.documentURI.startsWith('chrome-error:') || navigation?.responseStatus >= 400) return 'load_error';
  if (location.origin + '/' !== site || window !== top || !/^\/sign-up(?:\/|$)/.test(location.pathname)) return 'stop';
  if (step === 'signup') return 'done';

  const enabled = el => el.getClientRects().length && getComputedStyle(el).visibility === 'visible' &&
    !el.matches(':disabled') && !el.closest('[inert],[aria-disabled="true"],[aria-busy="true"]');
  const writable = el => enabled(el) && !el.readOnly;
  const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
  if (step === 'code_request' || step === 'code_filled') {
    const selector = 'input[autocomplete="one-time-code"],input[name="code"],input[id^="code-field"],input[data-input-otp],input.cl-otpCodeFieldInput';
    const fields = [...document.querySelectorAll(selector)].filter(writable);
    const single = fields.length === 1 && (fields[0].maxLength < 0 || fields[0].maxLength >= 6);
    const split = fields.length === 6 && fields.every(el => el.form === fields[0].form && el.maxLength === 1);
    if (!single && !split) return 'wait';
    if (step === 'code_request') return 'done';
    // The tab must remain offline. Write only the visible values: no keystrokes,
    // input/change events, focus changes, or second submit on the last digit.
    if (navigator.onLine || !/^\d{6}$/.test(code) || fields.some(el => el.value !== '')) return 'stop';
    fields.forEach((el, i) => set.call(el, single ? code : code[i]));
    return fields.map(el => el.value).join('') === code ? 'done' : 'stop';
  }

  // Wait for the registration dialog, not for unrelated scripts or images.
  const password = [...document.querySelectorAll('input[type="password"]')].find(writable);
  const form = password?.form;
  if (!form) return 'wait';
  if (new URL(form.action).origin !== location.origin) return 'stop';
  const email = [...form.querySelectorAll('input[type="email"],input[name="emailAddress"],input[autocomplete="email"]')].find(writable);
  if (!email) return 'wait';
  if (step === 'form') {
    for (const [field, value] of [[email, account.email], [password, account.password]]) {
      field.focus();
      set.call(field, value);
      field.dispatchEvent(new Event('input', { bubbles: true }));
      field.dispatchEvent(new Event('change', { bubbles: true }));
      field.blur();
    }
    return 'done';
  }
  if (step !== 'next' || email.value !== account.email || password.value !== account.password) return 'stop';
  const submit = [...form.querySelectorAll('button,[role="button"]')].find(el =>
    enabled(el) && getComputedStyle(el).pointerEvents !== 'none' && el.innerText.trim().toLowerCase() === 'continue');
  if (!submit) return 'wait';
  if (submit.closest('a') || (submit.form && submit.form !== form) ||
      (submit.hasAttribute('formaction') && new URL(submit.formAction).origin !== location.origin)) return 'stop';
  submit.click();
  return 'done';
}
