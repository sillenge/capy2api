// 本地 TLS IMAP 服务，只实现自动取码测试需要的协议命令。
import fs from 'node:fs';
import tls from 'node:tls';
import { once } from 'node:events';

export const mailboxTls = JSON.parse(fs.readFileSync(new URL('./fixtures/mailbox-tls.json', import.meta.url)));
export function verificationMail(email, code = '123456') {
  return Buffer.from(`From: Capy <verify@example.com>\r\nTo: ${email}\r\nDate: ${new Date().toUTCString()}\r\nSubject: Your Capy verification code\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nYour verification code is ${code}.\r\n`);
}
export function verificationQRMail(email, kind = 'otp', date = new Date()) {
  const png = fs.readFileSync(new URL(`./fixtures/capy-${kind}-qr.png`, import.meta.url));
  const folded = png.toString('base64').match(/.{1,76}/g).join('\r\n');
  return Buffer.from([
    'From: Capy <verify@clerk.capy.ai>', `To: ${email}`, `Date: ${date.toUTCString()}`,
    'Subject: Confirm your Capy registration', 'MIME-Version: 1.0', 'Content-Type: multipart/related; boundary="capy-qr"', '',
    '--capy-qr', 'Content-Type: text/html', '', '<p>Scan to verify.</p><img src="cid:capy-registration">',
    '--capy-qr', 'Content-Type: image/png; name="registration-qr.png"', 'Content-Transfer-Encoding: base64',
    'Content-ID: <capy-registration>', 'Content-Disposition: inline; filename="registration-qr.png"', '', folded,
    '--capy-qr--', '',
  ].join('\r\n'));
}
export async function mailboxFixture({ acceptLogin = () => true, acceptFolder = () => true } = {}) {
  const messages = [];
  const commands = [];
  const sockets = new Set();
  const server = tls.createServer(mailboxTls, (socket) => {
    sockets.add(socket);
    socket.on('close', () => sockets.delete(socket));
    socket.on('error', () => {});
    socket.write('* OK Local test mailbox\r\n');
    let pending = '';
    socket.on('data', (chunk) => {
      pending += chunk.toString();
      while (pending.includes('\r\n')) {
        const end = pending.indexOf('\r\n');
        const line = pending.slice(0, end);
        pending = pending.slice(end + 2);
        const [tag, ...rest] = line.split(' ');
        const command = rest.join(' ');
        // 保存命令种类，测试输出中不包含认证内容。
        commands.push(command.startsWith('LOGIN') ? 'LOGIN' : command);
        const ok = () => socket.write(`${tag} OK completed\r\n`);
        if (command === 'CAPABILITY') socket.write(`* CAPABILITY IMAP4rev1\r\n${tag} OK completed\r\n`);
        else if (command.startsWith('LOGIN ')) {
          if (acceptLogin(command)) ok();
          else socket.write(`${tag} NO [AUTHENTICATIONFAILED] Invalid login\r\n`);
        }
        else if (command.startsWith('LIST ')) socket.write(`* LIST (\\HasNoChildren) "/" "INBOX"\r\n${tag} OK completed\r\n`);
        else if (command.startsWith('EXAMINE ')) {
          if (!acceptFolder(command)) { socket.write(`${tag} NO Unknown mailbox\r\n`); continue; }
          socket.write(`* FLAGS (\\Seen)\r\n* ${messages.length} EXISTS\r\n* OK [UIDVALIDITY 1] valid\r\n* OK [UIDNEXT ${messages.length + 1}] next\r\n${tag} OK [READ-ONLY] completed\r\n`);
        } else if (command.startsWith('UID SEARCH ')) {
          const baseline = Number(command.match(/UID (\d+):\*/)?.[1] || 1);
          const uids = messages.map((_, index) => index + 1).filter((uid) => uid >= baseline);
          socket.write(`* SEARCH${uids.length ? ' ' + uids.join(' ') : ''}\r\n${tag} OK completed\r\n`);
        } else if (/^FETCH \d+:\d+ /.test(command)) {
          const [, first, last] = command.match(/^FETCH (\d+):(\d+) /);
          for (let uid = Number(first); uid <= Number(last) && uid <= messages.length; uid++) {
            const source = messages[uid - 1];
            const date = new Date().toUTCString().slice(5).replace(/^(\d+) (\w+) (\d+)/, '$1-$2-$3').replace('GMT', '+0000');
            socket.write(`* ${uid} FETCH (UID ${uid} RFC822.SIZE ${source.length} INTERNALDATE "${date}" FLAGS ())\r\n`);
          }
          ok();
        } else if (command.startsWith('UID FETCH ')) {
          const uid = Number(rest[2]);
          const source = messages[uid - 1];
          if (source) {
            if (command.includes('BODY.PEEK')) {
              socket.write(`* ${uid} FETCH (UID ${uid} BODY[]<0> {${source.length}}\r\n`);
              socket.write(source);
              socket.write(')\r\n');
            } else {
              const date = new Date().toUTCString().slice(5).replace(/^(\d+) (\w+) (\d+)/, '$1-$2-$3').replace('GMT', '+0000');
              socket.write(`* ${uid} FETCH (UID ${uid} RFC822.SIZE ${source.length} INTERNALDATE "${date}")\r\n`);
            }
          }
          ok();
        } else if (command === 'LOGOUT') socket.end(`* BYE\r\n${tag} OK completed\r\n`);
        else if (command === 'NOOP' || command === 'CLOSE') ok();
        else socket.write(`${tag} BAD unsupported test command\r\n`);
      }
    });
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  return {
    port: server.address().port, messages, commands,
    get connectionCount() { return sockets.size; },
    async close() {
      for (const socket of sockets) socket.destroy();
      await new Promise((resolve) => server.close(resolve));
    },
  };
}
