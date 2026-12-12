#!/usr/bin/env python3
"""Exercise the native plugin in a real CPA container against a recording upstream.
Run on the Pi with rootless Podman; requires a native plugin and a pre-pulled CPA image.
No real credentials or public upstream calls are used.
"""
import argparse
import http.server
import json
import pathlib
import subprocess
import tempfile
import threading
import time
import urllib.request


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--plugin', required=True, type=pathlib.Path)
    parser.add_argument('--image', default='docker.io/eceasy/cli-proxy-api:v8.1.15')
    args = parser.parse_args()
    observed = []

    class Upstream(http.server.BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def do_POST(self):
            body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
            observed.append((dict(self.headers), body))
            chunks = [{'type': 'thinking', 'thinking': [{'type': 'text', 'text': 'reason'}], 'closed': True},
                      {'type': 'text', 'text': 'E2E_OK'}]
            choice = {'index': 0, 'finish_reason': 'stop', 'response_error': {'format_error': None}}
            response = {'id': 'e2e', 'created': 1, 'model': body['model'], 'choices': [choice],
                        'usage': {'prompt_tokens': 10, 'completion_tokens': 5, 'total_tokens': 15}}
            if body.get('stream'):
                choice['delta'] = {'role': 'assistant', 'content': chunks}
                response['object'] = 'chat.completion.chunk'
                data = ('data: ' + json.dumps(response) + '\n\ndata: [DONE]\n\n').encode()
                content_type = 'text/event-stream'
            else:
                choice['message'] = {'role': 'assistant', 'content': chunks}
                response['object'] = 'chat.completion'
                data = json.dumps(response).encode()
                content_type = 'application/json'
            self.send_response(200)
            self.send_header('Content-Type', content_type)
            self.send_header('Content-Length', str(len(data)))
            self.end_headers()
            self.wfile.write(data)

    server = http.server.ThreadingHTTPServer(('127.0.0.1', 17796), Upstream)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    with tempfile.TemporaryDirectory(prefix='cpa-vibe-e2e-') as tmp:
        root = pathlib.Path(tmp)
        (root / 'plugins').mkdir()
        (root / 'plugins' / 'cpa-mistral-normalizer-v0.2.0.so').write_bytes(args.plugin.read_bytes())
        (root / 'config.yaml').write_text('''host: "127.0.0.1"
port: 17797
auth-dir: /tmp/e2e-auth
api-keys: [e2e-client-placeholder]
plugins:
  enabled: true
  dir: /test/plugins
  configs:
    cpa-mistral-normalizer:
      enabled: true
      vibe_models: [vibe-exclusive]
      vibe_version: "3.1.4"
openai-compatibility:
  - name: mock-mistral
    base-url: http://127.0.0.1:17796/v1
    api-key-entries:
      - api-key: upstream-placeholder
    models:
      - name: vibe-exclusive
      - name: unrelated-model
''')
        log = open(root / 'host.log', 'w+')
        proc = subprocess.Popen(['podman', 'run', '--rm', '--name', 'cpa-vibe-e2e', '--network', 'host',
                                 '-v', f'{root}:/test', args.image, '/CLIProxyAPI/CLIProxyAPI', '-config', '/test/config.yaml'], stdout=log, stderr=log)
        try:
            for _ in range(100):
                try:
                    urllib.request.urlopen('http://127.0.0.1:17797/', timeout=1).close()
                    break
                except Exception:
                    if proc.poll() is not None:
                        log.seek(0)
                        raise RuntimeError(log.read())
                    time.sleep(.1)
            else:
                raise RuntimeError('CPA did not start')
            for model, stream in [('vibe-exclusive', False), ('vibe-exclusive', True), ('unrelated-model', False)]:
                payload = {'model': model, 'messages': [{'role': 'system', 'content': 'preserve system'},
                           {'role': 'user', 'content': 'preserve user'}], 'stream': stream,
                           'tools': [{'type': 'function', 'function': {'name': 'probe', 'parameters': {'type': 'object'}}}]}
                req = urllib.request.Request('http://127.0.0.1:17797/v1/chat/completions',
                      data=json.dumps(payload).encode(), headers={'Content-Type': 'application/json',
                      'Authorization': 'Bearer e2e-client-placeholder', 'User-Agent': 'Original-E2E/1'})
                with urllib.request.urlopen(req, timeout=20) as resp:
                    raw = resp.read().decode()
                headers, body = observed[-1]
                expected = 'mistral-client-python/Mistral-Vibe/3.1.4' if model == 'vibe-exclusive' else 'Original-E2E/1'
                assert headers.get('User-Agent') == expected, (model, headers.get('User-Agent'), expected)
                if model == 'vibe-exclusive':
                    assert body.get('metadata', {}).get('call_source') == 'vibe_code', 'missing Vibe call_source'
                else:
                    assert 'metadata' not in body
                assert headers['Authorization'] == 'Bearer upstream-placeholder'
                assert body['messages'] == payload['messages'] and body['tools'] == payload['tools']
                if stream:
                    events = [json.loads(x[6:]) for x in raw.splitlines() if x.startswith('data: ') and x != 'data: [DONE]']
                    message = events[0]['choices'][0]['delta']
                    assert '[DONE]' in raw
                else:
                    message = json.loads(raw)['choices'][0]['message']
                assert message['content'] == 'E2E_OK' and message['reasoning_content'] == 'reason', raw
                assert 'response_error' not in raw
                print(f'PASS real CPA {model} stream={stream}: header, auth, prompts, tools, normalization')
            for endpoint, payload in [
                ('messages', {'model': 'vibe-exclusive', 'max_tokens': 128,
                              'messages': [{'role': 'user', 'content': 'preserve user'}],
                              'system': 'preserve system',
                              'tools': [{'name': 'probe', 'input_schema': {'type': 'object'}}]}),
                ('responses', {'model': 'vibe-exclusive', 'input': 'preserve user',
                               'instructions': 'preserve system',
                               'tools': [{'type': 'function', 'name': 'probe', 'parameters': {'type': 'object'}}]}),
            ]:
                req = urllib.request.Request('http://127.0.0.1:17797/v1/' + endpoint,
                      data=json.dumps(payload).encode(), headers={'Content-Type': 'application/json',
                      'Authorization': 'Bearer e2e-client-placeholder', 'User-Agent': 'Original-E2E/1'})
                with urllib.request.urlopen(req, timeout=20) as resp:
                    result = json.load(resp)
                headers, body = observed[-1]
                assert headers.get('User-Agent') == 'mistral-client-python/Mistral-Vibe/3.1.4'
                assert body.get('metadata', {}).get('call_source') == 'vibe_code', endpoint
                assert 'preserve user' in json.dumps(body['messages']) and body['tools']
                assert 'E2E_OK' in json.dumps(result), result
                print(f'PASS real CPA {endpoint}: translated body retains Vibe metadata and returns answer')
        finally:
            subprocess.run(['podman', 'stop', '-t', '2', 'cpa-vibe-e2e'], stdout=subprocess.DEVNULL, check=False)
            proc.wait(timeout=15)
            log.close()
            server.shutdown()


if __name__ == '__main__':
    main()
