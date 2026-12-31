"""Offline smoke test of the actual launcher, using temporary stores and a local upstream."""
from contextlib import contextmanager
import http.client
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import socket
import subprocess
import tempfile
import threading
import time
from urllib.parse import urlsplit

ROOT = Path(__file__).resolve().parents[1]
MODEL = 'deepseek/deepseek-v4.1-flash-ads'


def check(port, method, path, status, key=None, payload=None):
    conn = http.client.HTTPConnection('127.0.0.1', port, timeout=3)
    headers = {'Authorization': f'Bearer {key}'} if key else {}
    if key and path.startswith('/v1/messages'):
        headers = {'x-api-key': key, 'anthropic-version': '2023-06-01'}
    if payload is not None:
        headers['Content-Type'] = 'application/json'
    conn.request(method, path, body=json.dumps(payload) if payload is not None else None, headers=headers)
    response = conn.getresponse()
    body = response.read()
    conn.close()
    assert response.status == status, (path, response.status, body[:250])
    return body


@contextmanager
def gateway(data):
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        port = sock.getsockname()[1]
    env = {k: v for k, v in os.environ.items() if not k.startswith(('CAPY_', 'CAPY2API_'))}
    env.update(CAPY_RELAY_DATA=data, CAPY_PROXY_BIND=f'127.0.0.1:{port}', CAPY_SYSTEM_PROXY='off')
    args = [ROOT / 'start.sh']
    service = subprocess.Popen(args, env=env, cwd=data, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    try:
        for _ in range(100):
            if service.poll() is not None:
                raise RuntimeError('gateway exited at startup')
            try:
                health = json.loads(check(port, 'GET', '/healthz', 200))
                break
            except ConnectionRefusedError:
                time.sleep(0.05)
        else:
            raise RuntimeError('startup timeout')
        yield port, health, args, env
    finally:
        service.terminate()
        logs, _ = service.communicate(timeout=20)
    assert service.returncode == 0
    assert json.loads(Path(data, "gateway/config.json").read_text())["api_key"].encode() not in logs


with tempfile.TemporaryDirectory() as data:
    with gateway(data) as (port, health, args, env):
        assert health['live'] and not health['ready']
        config = Path(data, 'gateway/config.json')
        key = json.loads(config.read_text())['api_key']
        assert key and config.stat().st_mode & 0o077 == 0
        assert '注册测试' in check(port, 'GET', '/admin', 200).decode()
        check(port, 'GET', '/admin/api/overview', 401)
        check(port, 'GET', '/panel/', 302)
        check(port, 'GET', '/admin/api/gateway/keys', 401, key)
        check(port, 'GET', '/panel/api/keys', 401)
        check(port, 'GET', '/panel/api/keys', 200, key)
        check(port, 'GET', '/readyz', 503)
        index = json.loads(check(port, 'GET', '/v1', 200))
        assert index == json.loads(check(port, 'GET', '/v1/', 200))
        assert index['base_url'] == '/v1' and 'GET /v1/models' in index['endpoints']
        check(port, 'GET', '/v1/unknown', 404)
        check(port, 'POST', '/v1', 405)
        for path in ['/models', '/v1/models']:
            check(port, 'GET', path, 401)
        for path in ['/chat/completions', '/v1/chat/completions', '/v1/messages', '/v1/responses']:
            check(port, 'POST', path, 401)
        check(port, 'POST', '/v1/chat/completions', 503, key,
              {'model': MODEL, 'messages': [{'role': 'user', 'content': 'hello'}]})
        second = subprocess.run(args, env=env, capture_output=True, timeout=5)
        assert second.returncode and b'gateway' in second.stderr


class CapyMock(BaseHTTPRequestHandler):
    """Only the wire formats exercised by the gateway; no real credentials."""
    def log_message(self, *args):
        pass

    def reply(self, body, mime='application/json'):
        self.send_response(200)
        self.send_header('Content-Type', mime)
        self.end_headers()
        self.wfile.write((json.dumps(body) if mime == 'application/json' else body).encode())

    def do_POST(self):
        path = urlsplit(self.path).path
        if path == '/v1/client/sessions/sess_demo/tokens':
            if '__client=demo-cookie' not in self.headers.get('Cookie', ''):
                return self.send_error(401)
            return self.reply({'jwt': 'demo-session'})
        if self.headers.get('Authorization') != 'Bearer demo-session':
            return self.send_error(401)
        payload = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        if path == '/app/orgs/org_demo/jams':
            if payload.get('device') != {'deviceId': 'device_demo', 'workspace': {'kind': 'worktree'}} or not payload['message']:
                return self.send_error(400)
            jam = payload['jamId']
            self.server.turns[jam] = 1
            return self.reply({'id': jam})
        if path.endswith('/message'):
            jam = path.split('/')[-2]
            self.server.turns[jam] += 1
            return self.reply({'id': '003'})
        self.send_error(404)

    def do_GET(self):
        path = urlsplit(self.path).path
        if path.startswith('/api/v1/threads/') and path.endswith('/stream'):
            if self.headers.get('Authorization') != 'Bearer demo-public':
                return self.send_error(401)
            self.server.streams += 1
            return self.reply('event: assistant\ndata: {"callId":"a","text":"via-sse"}\n\n'
                              'event: transcript\nid: 002\ndata: {"source":"assistant","text":"via-sse"}\n\n'
                              'event: status\ndata: {"status":"idle"}\n\n', 'text/event-stream')
        if self.headers.get('Authorization') != 'Bearer demo-session':
            return self.send_error(401)
        if self.server.discovery_down and path in ['/app/models', '/app/orgs/org_demo/models/routing']:
            return self.send_error(503)
        if path == '/app/models':
            return self.reply([{'id': MODEL, 'auth': 'capy', 'pricing': {'input': 0, 'output': 0}}])
        if path == '/app/orgs/org_demo/models/routing':
            return self.reply({'credentials': []})
        if path.endswith('/events'):
            turn = self.server.turns[path.split('/')[-2]]
            block = {'type': 'tool_use', 'toolName': 'message_user',
                     'args': {'state': 'final', 'text': f'answer-{turn}'}}
            return self.reply({'items': [
                {'id': f'{2*turn-1:03}', 'kind': 'user', 'payload': {'actor': {'type': 'user'}}},
                {'id': f'{2*turn:03}', 'kind': 'assistant',
                 'payload': {'actor': {'type': 'agent'}, 'blocks': [block]}}]})
        self.send_error(404)


def check_sub2api_bridge(app, port):
    """Optional Docker integration using the temporary gateway and fixture key only."""
    env = dict(os.environ, CAPY_BRIDGE_PORT=str(port))
    bridge = subprocess.Popen([ROOT / 'sub2api-bridge.sh', app], env=env)
    try:
        def get(path, status, *args):
            response = subprocess.run(['docker', 'exec', app, 'wget', '-S', '-T', '3', '-O', '-',
                                       *args, f'http://127.0.0.1:{port}{path}'],
                                      capture_output=True, timeout=6)
            assert f'HTTP/1.1 {status} '.encode() in response.stderr, (path, response.stderr)
            return response.stdout

        for _ in range(150):
            assert bridge.poll() is None, 'bridge exited'
            probe = subprocess.run(['docker', 'exec', app, 'wget', '-q', '-T', '2', '-O', '-',
                                    f'http://127.0.0.1:{port}/v1'], capture_output=True, timeout=5)
            if probe.returncode == 0:
                assert json.loads(probe.stdout)['base_url'] == '/v1'
                break
            time.sleep(0.1)
        else:
            raise RuntimeError('bridge startup timeout')
        check(port, 'GET', '/admin', 200)
        for path in ['/admin', '/panel/api/keys', '/metrics']:
            get(path, 404)
        get('/v1/models', 401)
        get('/v1/chat/completions', 401, '--post-data', '{}')
        body = get('/v1/models', 200, '--header', 'Authorization: Bearer demo-client')
        assert [model['id'] for model in json.loads(body)['data']] == [MODEL]
    finally:
        bridge.terminate()
        bridge.wait(timeout=10)


def exercise_proxy(data, upstream):
    home = Path(data, 'gateway')
    (home / 'auths').mkdir(parents=True)
    address = f'http://127.0.0.1:{upstream.server_port}'
    config = {'api_key': 'demo-admin', 'api_keys': [{'name': 'client', 'key': 'demo-client'}],
              'clerk': {'frontend_api': address}, 'api': {'base': address},
              'realtime': {'enabled': False}, 'upstream': {'cache_metrics': False, 'request_timeout': '2s'}}
    (home / 'config.json').write_text(json.dumps(config))
    account = {'uid': 'user_demo', 'session_id': 'sess_demo', 'client_jwt': 'demo-cookie',
               'org_ids': ['org_demo'], 'device_id': 'device_demo', 'enabled': True}
    auth = home / 'auths/capy-user_demo.json'
    auth.write_text(json.dumps(account))
    chat = {'model': MODEL, 'messages': [{'role': 'user', 'content': 'hello'}]}
    key = 'demo-client'
    with gateway(data) as (port, health, _, _):
        assert health['ready']
        check(port, 'GET', '/readyz', 200)
        check(port, 'GET', '/panel/api/keys', 401, key)
        models = json.loads(check(port, 'GET', '/models', 200, key))
        assert [m['id'] for m in models['data']] == [MODEL]
        if app := os.getenv('CAPY_TEST_SUB2API_CONTAINER'):
            check_sub2api_bridge(app, port)
        restricted = {'name': 'restricted', 'key': 'limited-key', 'models': ['other']}
        check(port, 'POST', '/panel/api/keys', 200, 'demo-admin', {'keys': config['api_keys'] + [restricted]})
        assert not json.loads(check(port, 'GET', '/v1/models', 200, 'limited-key'))['data']
        check(port, 'GET', f'/v1/models/{MODEL}', 404, 'limited-key')
        check(port, 'GET', f'/v1/models/{MODEL}', 200, key)
        check(port, 'POST', '/v1/chat/completions', 403, 'limited-key', chat)
        check(port, 'POST', '/v1/chat/completions', 403, key, dict(chat, model='paid'))
        for alias in ('deepseek-v4.1-flash', 'deepseek-v4.1-flash-1017'):
            check(port, 'GET', f'/v1/models/{alias}', 404, key)
            check(port, 'POST', '/v1/chat/completions', 403, key, dict(chat, model=alias))
        answer = json.loads(check(port, 'POST', '/chat/completions', 200, key, chat))
        assert answer['model'] == MODEL
        assert answer['choices'][0]['message']['content'] == 'answer-1'
        tokens = check(port, 'POST', '/v1/messages/count_tokens', 200, key, chat)
        assert json.loads(tokens)['input_tokens'] > 0
        msg = check(port, 'POST', '/v1/messages', 200, key, dict(chat, max_tokens=100))
        assert json.loads(msg)['content'][0]['text'] == 'answer-1'
        result = check(port, 'POST', '/v1/responses', 200, key, {'model': MODEL, 'input': 'hello'})
        assert json.loads(result)['output'][0]['content'][0]['text'] == 'answer-1'
        assert len(upstream.turns) == 3
    assert (home / 'data/sessions.json').is_file(), 'session snapshot lost on shutdown'
    assert (home / 'data/responses.json').is_file(), 'response snapshot lost on shutdown'
    with gateway(data) as (port, *_):
        check(port, 'POST', '/v1/chat/completions', 403, 'limited-key', chat)
        chat['messages'] += [{'role': 'assistant', 'content': 'answer-1'}, {'role': 'user', 'content': 'continue'}]
        answer = check(port, 'POST', '/v1/chat/completions', 200, key, chat)
        assert json.loads(answer)['choices'][0]['message']['content'] == 'answer-2', 'lost sticky session'
        assert len(upstream.turns) == 3
    account['api_key'] = 'demo-public'
    auth.write_text(json.dumps(account))
    with gateway(data) as (port, *_):
        chat['messages'] = [{'role': 'user', 'content': 'stream please'}]
        stream = check(port, 'POST', '/v1/chat/completions', 200, key, dict(chat, stream=True))
        assert stream.count(b'via-sse') == 1 and b'data: [DONE]' in stream and upstream.streams == 1
    upstream.discovery_down = True
    with gateway(data) as (port, *_):
        check(port, 'GET', '/v1/models', 503, key)
        check(port, 'POST', '/v1/chat/completions', 503, key, dict(chat, model='paid'))
        assert len(upstream.turns) == 4, 'unverified model reached the upstream'
    # A device ID alone is not a tunnel credential. Fail before discovery,
    # streaming headers, or an upstream jam, even for a client-supplied ID.
    config['device_tunnel'] = {'enabled': True, 'allow_bash': False}
    (home / 'config.json').write_text(json.dumps(config))
    with gateway(data) as (port, health, *_):
        assert not health['ready']
        body = check(port, 'POST', '/v1/chat/completions', 503, key,
                     dict(chat, stream=True, device={'deviceId': 'client-override'}))
        assert json.loads(body)['error']['code'] == 'device_unbound'
        assert len(upstream.turns) == 4


with tempfile.TemporaryDirectory() as data, ThreadingHTTPServer(('127.0.0.1', 0), CapyMock) as mock:
    mock.turns, mock.streams, mock.discovery_down = {}, 0, False
    threading.Thread(target=mock.serve_forever, daemon=True).start()
    try:
        exercise_proxy(data, mock)
    finally:
        mock.shutdown()
