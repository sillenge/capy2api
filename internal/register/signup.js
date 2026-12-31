function signupStep({ step, site, bootstrap, account, code }) {
  if (location.href === bootstrap) return 'wait';
  const navigation = performance.getEntriesByType('navigation')[0];
  if (document.documentURI.startsWith('chrome-error:') || navigation?.responseStatus >= 400) return 'load_error';
  const preCode = ['signup', 'form', 'next', 'code_request', 'code_filled'].includes(step);
  if (location.origin + '/' !== site || window !== top) return 'stop';
  if (preCode && !/^\/sign-up(?:\/|$)/.test(location.pathname)) return 'stop';
  if (step === 'signup') return 'done';

  const enabled = el => el.getClientRects().length && getComputedStyle(el).visibility === 'visible' &&
    !el.matches(':disabled') && !el.closest('[inert],[aria-disabled="true"],[aria-busy="true"]');
  const writable = el => enabled(el) && !el.readOnly;
  const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
  const setValue = (el, value) => {
    const setter = el instanceof HTMLTextAreaElement
      ? Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set
      : set;
    setter.call(el, value);
  };
  const norm = value => (value || '').replace(/\s+/g, ' ').trim().toLowerCase();
  const text = el => norm(el.innerText || el.textContent || el.value || '');
  const bodyText = norm(document.body?.innerText || '');
  const otpSelector = 'input[autocomplete="one-time-code"],input[name="code"],input[id^="code-field"],input[data-input-otp],input.cl-otpCodeFieldInput';
  const actionableSelector = 'button,[role="button"],[role="radio"],[role="option"],a[href],label,input[type="submit"],input[type="button"],select,textarea';
  const findControl = labels => {
    const wanted = labels.map(norm);
    const candidates = [...document.querySelectorAll('button,[role="button"],[role="radio"],[role="option"],label,a[href],input[type="submit"],input[type="button"],li,div,span')]
      .filter(el => enabled(el) && getComputedStyle(el).pointerEvents !== 'none')
      .filter(el => !(el.tagName === 'A' && el.href && new URL(el.href, location.href).origin !== location.origin));
    const actions = candidates.filter(el => el.matches(actionableSelector));
    for (const target of wanted) {
      const exact = actions.find(el => text(el) === target);
      if (exact) return exact;
    }
    for (const target of wanted) {
      const exact = candidates.find(el => text(el) === target);
      if (exact) return exact;
    }
    // Continue/Skip are wrapped in layout divs with identical text. Always
    // prefer the actionable control over its wrapper, otherwise clicking the
    // wrapper does nothing and the flow appears stuck on the current step.
    for (const target of wanted) {
      const partial = actions.filter(el => text(el).startsWith(target) || text(el).includes(target));
      if (partial.length) return partial.sort((a, b) => text(a).length - text(b).length)[0];
    }
    for (const target of wanted) {
      const partial = candidates.filter(el => text(el).startsWith(target) || text(el).includes(target));
      if (partial.length) return partial.sort((a, b) => text(a).length - text(b).length)[0];
    }
    return null;
  };
  const clickControl = el => {
    el = el.closest('button,[role="button"],[role="radio"],[role="option"],a[href],label,input[type="submit"],input[type="button"]') || el;
    el.focus();
    el.click();
  };
  const typeValue = (el, value) => {
    el.focus();
    el.click();
    setValue(el, value);
    let input;
    try {
      input = new InputEvent('input', { bubbles: true, inputType: 'insertText', data: value });
    } catch {
      input = new Event('input', { bubbles: true });
    }
    el.dispatchEvent(input);
    el.dispatchEvent(new Event('change', { bubbles: true }));
    el.blur();
  };
  const state = window.__capySignupState || (window.__capySignupState = {});
  const continueClickedAt = () => {
    if (state.continueClickedAt) return state.continueClickedAt;
    try {
      const saved = Number(sessionStorage.getItem('capy-signup-continue-clicked'));
      if (saved) {
        state.continueClickedAt = saved;
        return saved;
      }
    } catch { /* Storage may be unavailable. */ }
    return 0;
  };
  const markContinueClicked = () => {
    const now = Date.now();
    state.continueClickedAt = now;
    try { sessionStorage.setItem('capy-signup-continue-clicked', String(now)); } catch { /* Storage may be unavailable. */ }
  };

  if (step === 'code_request' || step === 'code_filled') {
    if (step === 'code_request' && bodyText.includes('that email address is taken. please try another')) return 'registered';
    const fields = [...document.querySelectorAll(otpSelector)].filter(writable);
    const single = fields.length === 1 && (fields[0].maxLength < 0 || fields[0].maxLength >= 6);
    const split = fields.length === 6 && fields.every(el => el.form === fields[0].form && el.maxLength === 1);
    if (!single && !split) {
      if (step === 'code_request') {
        const clickedAt = continueClickedAt();
        if (!clickedAt) {
          markContinueClicked();
          return 'wait';
        }
        if (Date.now() - clickedAt >= 200000) {
          const retry = findControl(['continue']);
          if (retry) {
            clickControl(retry);
            markContinueClicked();
          }
        }
      }
      return 'wait';
    }
    if (step === 'code_request') return 'done';
    // Click each code input before entering its value and dispatch input
    // events so controlled inputs keep the verification code.
    if (!/^\d{6}$/.test(code) || fields.some(el => el.value !== '')) return 'stop';
    const dispatchInput = (el, value) => {
      let event;
      try {
        event = new InputEvent('input', { bubbles: true, inputType: 'insertText', data: value });
      } catch {
        event = new Event('input', { bubbles: true });
      }
      el.dispatchEvent(event);
    };
    for (let i = 0; i < (single ? 1 : 6); i++) {
      const current = [...document.querySelectorAll(otpSelector)].filter(writable);
      if (current.length !== (single ? 1 : 6)) return 'stop';
      const el = single ? current[0] : current[i];
      if (el.value !== '') return 'stop';
      el.focus();
      el.click();
      const value = single ? code : code[i];
      let inserted = false;
      try { inserted = document.execCommand('insertText', false, value) && el.value === value; } catch { /* Fall back below. */ }
      if (!inserted) {
        set.call(el, value);
        dispatchInput(el, value);
      }
    }
    const filled = [...document.querySelectorAll(otpSelector)].filter(writable);
    return filled.map(el => el.value).join('') === code ? 'done' : 'stop';
  }

  const dismissPasswordSavePrompt = () => {
    const dialogs = [...document.querySelectorAll('dialog[open],[role="dialog"],[role="alertdialog"]')]
      .filter(dialog => enabled(dialog) && /save (?:your )?password|password save/i.test(norm(dialog.innerText || dialog.textContent || '')));
    for (const dialog of dialogs) {
      const controls = [...dialog.querySelectorAll('button,[role="button"],a')].filter(enabled);
      const dismiss = controls.find(control => /^(never|not now|no thanks|close|cancel)$/i.test(text(control)));
      if (dismiss) {
        clickControl(dismiss);
        return true;
      }
    }
    return false;
  };
  if (dismissPasswordSavePrompt()) return 'wait';

  // Onboarding pages sometimes ignore the first click while a request is in
  // flight. Re-check the expected title and control before every click, then
  // retry every 15s until the next step's text appears.
  const retryClickInterval = 15000;
  const onTitle = title => norm(document.body?.innerText || '').includes(norm(title));
  const isChosen = el => {
    const control = el.closest('button,[role="radio"],[role="checkbox"],label') || el;
    if (control.matches('input')) return control.checked;
    if (control.getAttribute('aria-checked') === 'true' || control.getAttribute('aria-pressed') === 'true') return true;
    return Boolean(control.querySelector('input[type="radio"]:checked,input[type="checkbox"]:checked'));
  };
  const clickDue = (key, title, labels) => {
    if (!onTitle(title)) return false;
    const control = findControl(labels);
    if (!control) return false;
    const last = state[key] || 0;
    if (last && Date.now() - last < retryClickInterval) return false;
    clickControl(control);
    state[key] = Date.now();
    return true;
  };

  if (step === 'workspace_for') {
    if (bodyText.includes('what should we call you')) {
      if (!state.registrationCompleteReported) {
        state.registrationCompleteReported = true;
        return 'completed';
      }
      return 'done';
    }
    if (!bodyText.includes('who is this workspace for')) {
      // The OTP page may submit automatically. If it waits for a second
      // Continue, let any automatic submit settle before clicking it once.
      const fields = [...document.querySelectorAll(otpSelector)].filter(writable);
      if (fields.length) {
        if (!state.otpWaitStart) {
          state.otpWaitStart = Date.now();
          return 'wait';
        }
        if (Date.now() - state.otpWaitStart < 800) return 'wait';
        if (!state.otpContinueClicked) {
          const submit = findControl(['continue', 'verify', 'submit']);
          if (submit) {
            clickControl(submit);
            state.otpContinueClicked = true;
          }
        }
      }
      return 'wait';
    }
    if (!state.registrationCompleteReported) {
      state.registrationCompleteReported = true;
      return 'completed';
    }
    const option = findControl(['just me']);
    if (option && !isChosen(option)) {
      clickDue('justMeClickedAt', 'who is this workspace for', ['just me']);
      return 'wait';
    }
    clickDue('workspaceForClickedAt', 'who is this workspace for', ['continue']);
    return 'wait';
  }

  if (step === 'workspace_name') {
    if (bodyText.includes('bring a model subscription')) return 'done';
    if (!bodyText.includes('what should we call you')) return 'wait';
    const nameInput = [...document.querySelectorAll('input,textarea')].filter(writable).find(el =>
      !el.matches(otpSelector) && !['hidden', 'checkbox', 'radio', 'password', 'email', 'submit', 'button', 'file'].includes((el.type || '').toLowerCase()));
    if (!nameInput) return 'wait';
    const name = (account?.email || '').split('@')[0];
    if (!name) return 'stop';
    if (nameInput.value !== name) {
      typeValue(nameInput, name);
      return 'wait';
    }
    clickDue('workspaceNameClickedAt', 'what should we call you', ['continue']);
    return 'wait';
  }

  if (step === 'subscription') {
    if (bodyText.includes('connect github')) return 'done';
    if (!bodyText.includes('bring a model subscription')) return 'wait';
    clickDue('subscriptionClickedAt', 'bring a model subscription', ['continue']);
    return 'wait';
  }

  if (step === 'github') {
    if (bodyText.includes('a few things worth turning on')) return 'done';
    if (!bodyText.includes('connect github')) return 'wait';
    clickDue('githubClickedAt', 'connect github', ['skip', 'skip for now', 'not now']);
    return 'wait';
  }

  if (step === 'features') {
    if (!bodyText.includes('a few things worth turning on')) return 'done';
    clickDue('featuresClickedAt', 'a few things worth turning on', ['continue']);
    return 'wait';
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
  markContinueClicked();
  return 'done';
}
