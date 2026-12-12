#!/usr/bin/env python3
"""Small live smoke: real provider calls, token usage charged to configured credentials."""
import argparse
import json
import pathlib
import time
import urllib.request


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--base-url', default='http://127.0.0.1:8317/v1')
    parser.add_argument('--key-file', required=True, type=pathlib.Path)
    parser.add_argument('--model', required=True)
    args = parser.parse_args()
    key = args.key_file.read_text().strip()

    def call(endpoint, payload):
        started = time.monotonic()
        request = urllib.request.Request(args.base_url.rstrip('/') + '/' + endpoint,
                  data=json.dumps({'model': args.model, **payload}).encode(), headers={
                  'Authorization': 'Bearer ' + key, 'Content-Type': 'application/json',
                  'User-Agent': 'cpa-vibe-live-smoke/1'})
        with urllib.request.urlopen(request, timeout=3600) as response:
            raw = response.read().decode()
            elapsed = round(time.monotonic() - started, 2)
            print(f'HTTP {response.status} {endpoint} stream={payload.get("stream", False)} elapsed={elapsed}s', flush=True)
        if payload.get('stream'):
            assert 'data: [DONE]' in raw
            events = [json.loads(x[6:]) for x in raw.splitlines() if x.startswith('data: ') and x != 'data: [DONE]']
            for event in events:
                for choice in event.get('choices', []):
                    content = choice.get('delta', {}).get('content')
                    assert content is None or isinstance(content, str)
            return ''.join(choice.get('delta', {}).get('content') or '' for event in events for choice in event.get('choices', []))
        return json.loads(raw)

    messages = [{'role': 'user', 'content': 'Reply exactly VIBE_SMOKE_OK.'}]
    for stream in [False, True]:
        result = call('chat/completions', {'messages': messages, 'max_tokens': 4096, 'stream': stream})
        text = result if stream else result['choices'][0]['message']['content']
        assert isinstance(text, str) and 'VIBE_SMOKE_OK' in text
    for endpoint, payload in [('messages', {'messages': messages, 'max_tokens': 4096}),
                              ('responses', {'input': messages, 'max_output_tokens': 4096})]:
        result = call(endpoint, payload)
        assert 'VIBE_SMOKE_OK' in json.dumps(result)
    tools = [{'type': 'function', 'function': {'name': 'echo_marker', 'description': 'Returns the marker',
              'parameters': {'type': 'object', 'properties': {'marker': {'type': 'string'}}, 'required': ['marker']}}}]
    messages = [{'role': 'user', 'content': 'Call echo_marker with marker VIBE_TOOL_OK; after its result reply exactly VIBE_TOOL_OK.'}]
    result = call('chat/completions', {'messages': messages, 'tools': tools, 'max_tokens': 4096,
                  'tool_choice': {'type': 'function', 'function': {'name': 'echo_marker'}}})
    assistant = result['choices'][0]['message']
    calls = assistant['tool_calls']
    assert calls and calls[0]['function']['name'] == 'echo_marker'
    # Standard OpenAI conversation fields; normalized reasoning is display-only.
    assistant = {k: v for k, v in assistant.items() if k in ('role', 'content', 'tool_calls')}
    messages += [assistant] + [{'role': 'tool', 'tool_call_id': item['id'], 'content': 'VIBE_TOOL_OK'} for item in calls]
    result = call('chat/completions', {'messages': messages, 'tools': tools, 'max_tokens': 4096, 'tool_choice': 'none'})
    assert 'VIBE_TOOL_OK' in result['choices'][0]['message']['content']
    print('PASS live chat, SSE, Messages, Responses and tool round trip', flush=True)


if __name__ == '__main__':
    main()
