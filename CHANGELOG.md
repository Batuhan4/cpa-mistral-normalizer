# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses
[Semantic Versioning](https://semver.org/).

## [Unreleased]

## [0.2.1] - 2026-12-13

### Fixed
- Complete the six-platform release matrix with a native Windows ARM64 DLL.
  Pin and checksum the ARM64 LLVM-MinGW C toolchain, run native C-ABI tests,
  and verify the DLL PE architecture before packaging.
- Require all six exact archive names before publishing; a five-platform
  release can no longer pass the release gate. No request/response behavior changes.

## [0.2.0] - 2026-12-12

### Added
- Opt-in Vibe request User-Agent profile, configured with explicit `vibe_models`
  and `vibe_version`, applied only after selection for OpenAI upstream requests.
- Post-translation request normalization adds Vibe `metadata.call_source`, preserving
  existing metadata and explicit caller sources. Real CPA end-to-end harness covers
  Chat Completions (including streaming), Messages, Responses and unrelated routes.
- Config validation rejects wildcard models and malformed versions; request bodies
  and authentication remain unchanged. Default response-only behavior is preserved.

## [0.1.1] - 2026-11-25

### Security
- Rebuilt with Go 1.26.11: stdlib security fixes. Build image pinned to
  `golang:1.26.11-bookworm@sha256:dc40a13b…`; the release workflow uses Go 1.26.11.

## [0.1.0] - 2026-11-06

First release, built and tested against CLIProxyAPI v8.0.48 (plugin C ABI 1).

### Added
- `response_before_translator` normalizer: Mistral chat-completions content chunk lists
  (`thinking` + `text`) become a `content` string plus a `reasoning_content` string, in
  non-streaming responses and in every stream phase (thinking-only deltas, the transition delta,
  plain string deltas pass through).
- Removal of Mistral's non-standard `choices[].response_error` object (`strip_response_error`,
  default on).
- Plugin config: `models` (path.Match globs on the upstream model name, default `["*"]`) and
  `strip_response_error`; hot reload via `plugin.reconfigure`, invalid configs rejected with the
  previous settings kept.
- Payloads that need no change are returned untouched (empty body, so CPA keeps its bytes).
- Request decoding that skips the attached request bodies, so unrelated stream chunks cost
  microseconds.
- Panic containment at every C entry point; C-ABI tests (`-tags cabitest`).
- Reproducible c-shared build in a pinned `golang:1.26.8-bookworm` image; lint with pinned
  golangci-lint; store packaging (`make package`, `tools/storezip`) and a release workflow.
