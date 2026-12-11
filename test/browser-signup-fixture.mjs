import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';

// Change the fixed origin at compile time only. Neither production configuration
// nor the browser-test endpoint can point a registration at an arbitrary URL.
export async function browserSignupFixture(root, temp, listen) {
  const visits = [];
  const otp = Promise.withResolvers();
  const asset = Promise.withResolvers();
  const dialogDelay = process.env.CAPY_TEST_SLOW_LOAD === '1' ? 41000 : 250;
  const navigations = [];
  let signupStatus = 200;
  let split = false;
  const email = 'single-browser@example.test';
  const signupPassword = '  example"\\<&中文123!  ';
  const signupPage = delay => `<script async src="/slow.js"></script>
      <dialog><form><input type="email"><input type="password"><button disabled>Continue</button></form></dialog>
      <script>
        setTimeout(() => document.querySelector('dialog').showModal(), ${delay});
        const form = document.forms[0];
        form.oninput = () => { form.querySelector('button').disabled = false; };
        form.onsubmit = event => {
          event.preventDefault();
          const [user, pass] = form.elements;
          if (user.value !== ${JSON.stringify(email)} || pass.value !== ${JSON.stringify(signupPassword)}) return fetch('/wrong');
          fetch('/clicked').then(() => {
            form.innerHTML = '${split ? '<input class="cl-otpCodeFieldInput" maxlength="1">'.repeat(6) : '<input autocomplete="one-time-code">'}<button>Continue</button>';
            // Detect automatic input, change or submit events even while offline.
            form.oninput = form.onchange = () => form.reset();
            form.onsubmit = event => { event.preventDefault(); fetch('/wrong'); };
          });
        };
      </script>`;
  const site = await listen(http.createServer(async (req, res) => {
    if (req.url === '/slow.js') {
      await asset.promise;
      res.writeHead(200, { 'content-type': 'text/javascript' }).end();
      return;
    }
    if (req.url !== '/favicon.ico') visits.push(req.url);
    res.setHeader('content-type', 'text/html;charset=utf-8');
    if (req.url === '/sign-up') {
      navigations.push(req.headers);
      res.statusCode = signupStatus;
      return res.end(signupPage(navigations.length === 1 ? dialogDelay : 100));
    }
    if (req.url === '/clicked') await otp.promise;
    res.end();
  }));
  const source = path.join(root, 'internal/register/signup.go');
  const replacement = path.join(temp, 'signup.go');
  const overlay = path.join(temp, 'overlay.json');
  const original = fs.readFileSync(source, 'utf8');
  const patched = original.replace('const signupURL = "https://capy.ai/"', `const signupURL = "${site}/"`);
  assert.notEqual(patched, original);
  fs.writeFileSync(replacement, patched);
  fs.writeFileSync(overlay, JSON.stringify({ Replace: { [source]: replacement } }));
  process.env.CAPY_PROXY_BIN = path.join(temp, 'capy-proxy');
  execFileSync('go', ['build', '-overlay', overlay, '-o', process.env.CAPY_PROXY_BIN, './cmd/capy-proxy'], { cwd: root });
  return {
    input: { target: 'signup', email, signupPassword }, visits, navigations, dialogDelay,
    showCode: otp.resolve, finishLoad: asset.resolve,
    splitCode() { split = true; },
    failSignup() { signupStatus = 503; },
  };
}
