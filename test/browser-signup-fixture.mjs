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
  let taken = false;
  const email = 'single-browser@example.test';
  const signupPassword = '  example"\\<&中文123!  ';
  const signupPage = delay => `<script async src="/slow.js"></script>
      <dialog><form><input type="email"><input type="password"><button disabled>Continue</button></form></dialog>
      <script>
        const taken = ${taken};
        setTimeout(() => document.querySelector('dialog').showModal(), ${delay});
        const form = document.forms[0];
        form.oninput = () => { form.querySelector('button').disabled = false; };
        const onboard = () => {
          let stage = 0;
          const render = html => { document.body.innerHTML = html; };
          const show = () => {
            if (stage === 0) {
              render('<main><h1>Who is this workspace for</h1><div role="radiogroup"><button type="button" id="just-me" role="radio" aria-checked="false"><span><span>Just me</span><span>Your repos, your plan</span></span><span></span></button><button type="button" id="team" role="radio" aria-checked="false"><span><span>My team</span><span>Shared threads and reviews</span></span><span></span></button></div><div class="actions"><button type="button" id="next" disabled>Continue <span>↵</span></button></div></main>');
              document.getElementById('just-me').onclick = () => {
                document.getElementById('just-me').setAttribute('aria-checked', 'true');
                document.getElementById('next').disabled = false;
              };
              document.getElementById('next').onclick = () => { stage = 1; show(); };
            } else if (stage === 1) {
              render('<main><h1>What should we call you?</h1><input id="workspace-name" type="text"><div class="actions"><button type="button" id="next" disabled>Continue <span>↵</span></button></div></main>');
              const input = document.getElementById('workspace-name');
              const next = document.getElementById('next');
              input.oninput = () => { next.disabled = !input.value.trim(); };
              next.onclick = () => {
                fetch('/name/' + encodeURIComponent(input.value)).finally(() => { stage = 2; show(); });
              };
            } else if (stage === 2) {
              render('<main><h1>Bring a model subscription</h1><div class="actions"><button type="button" id="next">Continue <span>↵</span></button></div></main>');
              document.getElementById('next').onclick = () => { stage = 3; show(); };
            } else if (stage === 3) {
              render('<main><h1>Connect GitHub</h1><div class="actions"><button type="button" id="skip">Skip <span>↵</span></button></div></main>');
              document.getElementById('skip').onclick = () => { stage = 4; show(); };
            } else {
              render('<main><h1>A few things worth turning on</h1><div class="actions"><button type="button" id="next">Continue <span>↵</span></button></div></main>');
              document.getElementById('next').onclick = () => {
                fetch('/workspace-created').finally(() => {
                  render('<main><h1>Welcome</h1></main>');
                });
              };
            }
          };
          show();
        };
        form.onsubmit = event => {
          event.preventDefault();
          const [user, pass] = form.elements;
          if (user.value !== ${JSON.stringify(email)} || pass.value !== ${JSON.stringify(signupPassword)}) return fetch('/wrong');
          if (taken) {
            form.innerHTML = '<p>That email address is taken. Please try another</p>';
            return;
          }
          fetch('/clicked').then(() => {
            form.innerHTML = '${split ? '<input class="cl-otpCodeFieldInput" maxlength="1">'.repeat(6) : '<input autocomplete="one-time-code">'}<button>Continue</button>';
            // Accept input only after clicking the code field, matching the site.
            let armed = false;
            form.onclick = event => { if (event.target.matches('input')) armed = true; };
            form.oninput = event => {
              if (!armed || !event.target.matches('input')) { form.reset(); return; }
              armed = false;
            };
            form.onsubmit = event => {
              event.preventDefault();
              const code = [...form.querySelectorAll('input')].map(field => field.value).join('');
              if (!/^[0-9]{6}$/.test(code)) return fetch('/wrong');
              onboard();
            };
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
    emailTaken() { taken = true; },
    clearTaken() { taken = false; },
    failSignup() { signupStatus = 503; },
    allowSignup() { signupStatus = 200; },
  };
}
