# cpa-mistral-normalizer

A [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) (CPA) plugin that makes
[Mistral](https://docs.mistral.ai/capabilities/reasoning)'s reasoning output look like ordinary
OpenAI chat-completions output, with the reasoning in a separate `reasoning_content` string (the
DeepSeek convention). CPA's own translators then turn it into clean Responses, Claude Messages
and Gemini output, exactly as they do for DeepSeek-style providers.

```
Mistral /v1/chat/completions ──▶ CPA openai-compatibility executor
                                      │ response.normalize_before  ◀── this plugin
                                      ▼
                       CPA translator (openai → openai / openai-response / claude / gemini)
                                      ▼
                                   client
```

Built and tested against **CPA v8.0.48**, plugin C ABI version 1.

## Why

When a Mistral model reasons, the API returns the assistant `content` as a **list of chunks**
instead of a string:

```json
"content": [
  {"type": "thinking", "thinking": [{"type": "text", "text": "17*23 = 391."}], "closed": true},
  {"type": "text", "text": "391"}
]
```

Streams carry the same list in `delta.content`: first lists that hold only a thinking chunk, then
one transition list with the last thinking piece and the first text piece, then plain strings.
The last choice also carries a non-standard `response_error` validation object.

OpenAI-style clients expect a string there. Through CPA the effect is:

- `/v1/chat/completions`: clients get a list where they expect a string (JavaScript clients that
  do `text += delta.content` print `[object Object]`);
- `/v1/responses`: the whole chunk JSON ends up in `output_text`;
- `/v1/messages` (Claude format): the chunk JSON ends up in the text block.

This plugin rewrites the upstream payload **before** CPA translates it:

| Upstream (Mistral)                                  | After the plugin                                     |
|-----------------------------------------------------|------------------------------------------------------|
| `message.content` = `[thinking…, text…]`            | `content` = joined text, `reasoning_content` = joined thinking |
| `message.content` = thinking only, with `tool_calls` | `content: null`, `reasoning_content` set, `tool_calls` unchanged |
| `message.content` = thinking only, no tool calls     | `content: ""`, `reasoning_content` set               |
| `delta.content` = `[thinking]`                      | no `content` key, `delta.reasoning_content` = the piece |
| `delta.content` = `[thinking, text]` (transition)   | `delta.content` = text, `delta.reasoning_content` = thinking |
| `content` = a plain string                          | unchanged                                            |
| `choices[].response_error`                          | removed (configurable)                               |

Everything else in the payload (`id`, `usage`, `finish_reason`, `tool_calls`, unknown fields) is
kept as sent. When nothing needs changing, the plugin returns an empty body and CPA keeps the
original bytes untouched.

## How it hooks into CPA

The plugin registers one capability, `response_before_translator`
(`response.normalize_before`). CPA calls it from its translator registry for every upstream
response, non-streaming responses once and streams once per SSE line, **before** the native
protocol translator runs. That is the only point where the payload is still in the provider's
OpenAI format whatever endpoint the client used. The later hooks (`response_after_translator`,
response and stream-chunk interceptors) see the already translated output, which is too late.

The hook tells the plugin the upstream format (`FromFormat`), the upstream model name, and the
client and provider request bodies. It does **not** say which provider, credential or base URL
served the response. Scoping is therefore by upstream format and model name:

1. `FromFormat` must be `openai` (chat completions from an OpenAI-compatible provider);
2. the upstream model must match one of the `models` patterns (CPA's thinking suffix such as
   `model(high)` is ignored);
3. the payload must contain list-shaped `content` (or `response_error`, when stripping it).

Content lists with chunk types other than `text` and `thinking` (images, references, ...) are
left as they are, so nothing is ever dropped.

## Configuration

```yaml
plugins:
  enabled: true
  dir: "plugins"
  configs:
    cpa-mistral-normalizer:
      enabled: true
      priority: 10
      # Upstream model names to normalize: path.Match globs, case-insensitive.
      # Default ["*"]: every OpenAI-format upstream response.
      models:
        - "mistral-*"
        - "magistral-*"
      # Remove Mistral's non-standard choices[].response_error object (default true).
      strip_response_error: true
```

- The default `["*"]` is safe on its own: only list-shaped `content` with `thinking`/`text`
  chunks is rewritten, and string content is never touched. List the upstream model names your
  Mistral provider serves when you want a hard guarantee that no other provider's responses are
  ever rewritten (for example when another provider might send `response_error` or content lists).
- Use the **upstream** names (the `name` of the model under `openai-compatibility`), not the
  alias clients use.
- `models` may also be one comma-separated string.
- The config is re-read on every CPA config reload (`plugin.reconfigure`) and swapped atomically.
  An invalid config (bad YAML, a non-string entry, a malformed glob) is rejected with an error and
  the previous settings stay active.

## Cost

CPA attaches both request bodies to every call of this hook, including every stream chunk, and
calls it for every provider once any plugin declares the capability. The plugin itself skips
unrelated payloads in a few microseconds without decoding the request bodies (about 8 µs for a
chunk with 2 × 250 KB of conversation attached). CPA's own encoding of the call is the larger
part: roughly 0.7 ms per chunk for 2 × 250 KB of conversation on a modern x86 core, growing
linearly with conversation size. Weigh that against your traffic before enabling it on a busy
instance.

## Build

Everything runs in pinned containers; nothing is installed on the host.

```sh
make check   # go vet, golangci-lint v2.13.2, go test -race (with and without -tags cabitest)
make build   # dist/linux-amd64/cpa-mistral-normalizer-v0.1.1.so (+ .sha256)
```

The build uses `golang:1.26.11-bookworm@sha256:dc40a13b…`, `GOFLAGS=-mod=readonly`,
`GOTOOLCHAIN=local`, `-trimpath`, `-buildvcs=true`, `-ldflags='-s -w -buildid='` and
`-buildmode=c-shared`. The only dependency is `gopkg.in/yaml.v3 v3.0.1` (to read the plugin
config); the plugin does not link the CPA SDK. Building the same commit from a clean checkout
reproduces the checksum byte for byte. The library links only against `libc.so.6` and exports
`cliproxy_plugin_init` plus Go's own export wrappers. The image is Debian bookworm, the same base
as CPA's release image, so the glibc baseline matches.

When `make` itself runs as root (for example because Docker needs root), pass
`HOST_UID=<uid> HOST_GID=<gid>` so the build output belongs to your user, and `CACHE_DIR=` to
reuse your Go module cache.

## Install from the CLIProxyAPI plugin store

Once listed, install `cpa-mistral-normalizer` from the Management Center. A store install
rewrites `config.yaml` with a `plugins.configs.cpa-mistral-normalizer` block holding a `store:`
section and the defaults; put `models` / `strip_response_error` **into that block** rather than
adding a second one.

Release assets follow the store layout: one `cpa-mistral-normalizer_<version>_<goos>_<goarch>.zip`
per platform (`darwin_amd64`, `darwin_arm64`, `linux_amd64`, `linux_arm64`, `windows_amd64`),
each holding the library at the zip root, plus one `checksums.txt`. The `Release` GitHub Actions
workflow builds every platform natively and publishes them when a `v<version>` tag is pushed.
Locally, `make build && make package` produces the linux/amd64 zip in `dist/store/`.

## Install into CPA manually

1. Make sure `plugins.dir` is a bind mount (in the Docker image it resolves to
   `/CLIProxyAPI/plugins`); otherwise the plugin vanishes when the container is recreated.
2. Copy the library as `plugins/<goos>/<goarch>/cpa-mistral-normalizer-v<version>.<so|dylib|dll>`
   (the file name defines the plugin id and version) and verify its SHA-256.
3. Add the `plugins.configs.cpa-mistral-normalizer` block above and let CPA reload its config.
4. Check the log for `plugin registered plugin_id=cpa-mistral-normalizer`, then send a reasoning
   request to a Mistral model through `/v1/chat/completions` (stream and non-stream) and
   `/v1/responses`: `content` / `output_text` must be plain text, and the reasoning must arrive
   separately.

Rollback: set `enabled: false` in the block (or remove it) and let CPA reload; no restart needed.

## Security

A CPA plugin is a native library loaded into the CPA process, with access to everything CPA can
reach. This one:

- uses only the Go standard library plus `gopkg.in/yaml.v3`;
- opens no files or sockets, starts no processes, reads no environment, logs nothing, and never
  calls back into the host (the host table is stored only to honour the init/shutdown contract);
- sees response bodies and the request bodies CPA attaches to the hook, and returns only the
  rewritten response body;
- contains panics at every C entry point, so a bad payload can never crash CPA; errors make CPA
  keep the original payload.

## Limitations

- Scoping is by model name only, because the hook does not expose the provider or base URL.
- Only `text` and `thinking` chunks are flattened; other chunk types leave the content untouched.
- `closed: false` thinking chunks (truncated reasoning) are flattened like closed ones.
- The rewritten JSON is re-encoded: object keys are reordered and whitespace is compacted. Values
  and numbers are kept exactly.

## Development

```sh
go test ./...                    # unit tests (transform, config, scoping, request decoding)
go test -tags cabitest ./...     # also drives the exported C entry points
go test -run x -bench . .        # per-chunk cost
```

The tests use payload shapes recorded from Mistral's API.

## License

MIT, see [LICENSE](LICENSE).

## Opt-in Vibe request profile (v0.2.0)

The response normalizer remains enabled by default. To additionally use Vibe's
Mistral SDK User-Agent profile, explicitly select upstream models and a verified
CLI version in the plugin block:

```yaml
vibe_models:
  - devstral-exclusive-upstream-name
vibe_version: "3.1.4" # verified integration profile; update deliberately
```

This registers `request_interceptor` and `request_normalizer`. The header hook runs on `request.intercept_after`,
for an OpenAI target and an exact, case-insensitive selected upstream model name
(thinking suffixes are ignored). No wildcard matching or default version is used.
The emitted User-Agent is `mistral-client-python/Mistral-Vibe/<version>`.
The request normalizer adds `metadata.call_source="vibe_code"` after CPA native
translation, including for Messages and Responses clients. Existing metadata and
a caller-provided `call_source` are preserved. Prompts, messages, tools,
authorization and session headers are preserved.
Remove `vibe_models` and reconfigure to disable the request profile.

**Scope:** use only upstream names exclusive to Mistral routes. The interceptor
ABI does not expose a dependable selected provider identity; a shared upstream
name cannot safely distinguish Mistral from another provider. Client aliases are
never used to activate the profile. CPA provider-level custom headers may override
the interceptor's User-Agent: check the actual outgoing request when deploying.

The profile follows the official Vibe User-Agent and call-source implementations:
https://github.com/mistralai/mistral-vibe/blob/main/vibe/utils/http.py
https://github.com/mistralai/mistral-vibe/blob/v2.18.0/vibe/core/telemetry/types.py
This profile uses existing Mistral credentials and provider routing. It does not
implement Vibe login, token refresh or the Vibe session runtime.

End-to-end check on the Pi (native arm64 plugin, rootless Podman, no real keys):

```sh
python3 scripts/e2e.py --plugin /path/to/native-plugin.so --image docker.io/eceasy/cli-proxy-api:v8.1.15
```

The harness uses loopback ports 17796 and 17797. It checks the actual upstream
headers and metadata, prompt/tool preservation, streaming, response normalization,
Messages/Responses translation, and an unrelated model. Use an idle pair of ports.

Release v0.2.1 completes all six store targets: Linux, macOS and Windows, each
on amd64 and arm64. Windows ARM64 builds and C-ABI tests run on a native ARM64
runner with a pinned, checksummed LLVM-MinGW toolchain; the DLL machine type is
checked before packaging. Publication requires all six exact archive names.
