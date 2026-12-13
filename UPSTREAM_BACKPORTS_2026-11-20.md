# Upstream feature backports (2026-11-20)

Reference repository: `/home/narwal/workdir/CLIProxyAPI`

Reference baseline: `origin/main` at `v8.0.79` (`6faa8d20`, 2026-11-19).

Production repository: `/home/narwal/workdir/tools/CLIProxyAPI`, module `github.com/router-for-me/CLIProxyAPI/v7`.

The source v7 worktree was already dirty before this batch. Existing changes were preserved and the production artifact was built from the complete current worktree.

## Implemented

| Community commits | v7 implementation |
| --- | --- |
| `6faa8d20` | Codex final-upstream function schemas now recursively remove unsupported `uniqueItems` keywords while preserving literal properties and default/enum/example data named `uniqueItems`. |
| `e1384430`, `e21cf8a5`, `f08cb931` | Claude tool-result and user-turn documents now preserve base64 PDFs, text/content documents, HTTP URL files/images, metadata headers, and explicit unsupported-document placeholders across Codex, OpenAI Chat, Gemini, Gemini CLI, Antigravity, and Claude Responses translation paths. |
| `e3d19b24` | OpenAI Chat audio is emitted to Codex as nested `input_audio {data, format}` instead of flattened fields. |
| `f00a3d39`, `cc1d5d78`, `25501b6b`, `9f6672f5` | Payload rules support ordered literal and Go RE2 replacements for `system`, `developer`, and `user` role positions or concrete JSON paths. Replace runs after override writes and before filters. |
| `bf834311`, `34a01b76` | Claude, Codex, and OpenAI-compatible API keys support opt-in `connection-pool` settings. Pools are isolated by credential, bounded to 512 transports, inherit group settings for OpenAI-compatible entries, and default off. |
| `7a687f42`, `40c16182` | `routing.session-affinity-rebind-on` supports `any`, `quota`, and `never`. Quota mode preserves bindings across transient failures; never mode refuses cross-credential failover for established sessions and keeps the binding until expiry/recovery. Both selector and scheduler-backed single/mixed routing paths enforce the policy. |
| `519d590e` | `streaming.send-keepalive-before-ft` emits SSE comment heartbeats while OpenAI, OpenAI Responses, Claude, Gemini, and Gemini CLI stream bootstrap is still waiting for the first upstream payload. Headers are committed lazily, so fast pre-commit failures still return normal JSON errors. |
| `89e472f3`, `01551f5f`, `bd5ec531`, `24840fdd`, `6d7e6a3b` | Usage Detail now carries cache TTL buckets, modality token counts, server-side tool counters, iteration usage, image/media metadata, service-tier/cost data, and GEO/speed fields. Anthropic, OpenAI/Codex/xAI-style, Gemini, Vertex, AI Studio, and Antigravity parsers populate the supported upstream fields, and Redis usage records preserve them. |
| `58c0f6a2` | Codex client-executed `tool_search` is supported on Claude Responses routes: declarations become Claude tools, search calls/results are replayed as `tool_use`/`tool_result`, discovered tools from history are added to the final tools array, and Claude search calls are mapped back to streaming and non-streaming `tool_search_call` items. Native deferred tool loading remains a later option. |
| `db7f177d` | Codex executions now retain a bounded, 24-hour session-scoped instructions baseline. Missing or null `instructions` are filled before thinking/request normalization across HTTP, compact, streaming, and WebSocket paths; explicit empty strings and oversized values are not replaced or cached. The implementation is process-local and intentionally does not add the v8 strict start/reuse marker protocol. |

## Verification

Passed:

- `go test ./internal/... -count=1`
- `go test ./sdk/... -count=1`
- targeted `-race` tests for connection pools, payload replacements, session-affinity rebind behavior, and Claude document/media translators
- `git diff --check`

## Notes

- `connection-pool` currently applies to Claude API keys, Codex API keys, and OpenAI-compatible providers because those paths synthesize credential records before executor selection. Gemini API keys and OAuth credentials keep their existing transport behavior in this batch.
- Session affinity `never` returns `session_auth_retry` (503) or `session_auth_unavailable` (429) instead of routing the session to another credential. Retry selection returns this refusal rather than the preceding upstream error.
- Payload replacement path queries support the existing v7 resolver syntax, including `#(...)` selection and `#` projections. Arbitrary wildcard-map traversal is not included in this batch.

## Production release

- Version label: `v7.1.40-266-g8514c0f4-dirty`
- Commit label: `8514c0f4`
- First batch Linux/amd64 Go binary SHA-256: `0553d9f5f6d212e7c6375d47c5821c0048de3950b1f0432f30daf903f4574189`
- Structured usage + pre-first-token keepalive SHA-256: `40f4cc00bb90921db1fb5c4d1d7913c2829b377c2525c75d4af2e9fd0d494ecb`
- Claude Responses tool_search SHA-256: `f63cbc5e19d511cc25c8280ffb6be72dce51753d7c31b59624295ec07e146b63`
- Codex session instructions SHA-256: `5c97a79ee9770b4ab13a2f0c6def634d0c7d55fa82830cc2dcdf104f3f400368`
- Session affinity never mode SHA-256: `a87a4516582d6d281a3248c53232ca375a4a3cfc3cff764a86a2d923f8ec5f65`
- Service: `cpa` active, ready check passed
- Deployment durations: first batch 63 seconds; structured usage batch 50 seconds; tool_search batch 74 seconds; session instructions batch 50 seconds; never mode batch 57 seconds
- Rollback: not triggered
