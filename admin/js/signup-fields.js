export function randomSignupPassword() {
  // A 64-character alphabet gives each character exactly six random bits.
  const alphabet = 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789!@#$%&*?';
  let password;
  do {
    password = Array.from(crypto.getRandomValues(new Uint8Array(16)), n => alphabet[n & 63]).join('');
  } while (!/[A-Z]/.test(password) || !/[a-z]/.test(password) || !/\d/.test(password) || !/\W/.test(password));
  return password;
}

export function validSignupEmail(email) {
  const field = document.createElement('input');
  field.type = 'email';
  field.value = email;
  return email.length <= 254 && /^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(email) && field.validity.valid;
}
