# Upstream Gemini backports (2026-11-24)

Reference repository: `/home/narwal/workdir/CLIProxyAPI`

Reference baseline: `v8.1.2` (`85225381`, 2026-11-23).

Production repository: `/home/narwal/workdir/tools/CLIProxyAPI`, module
`github.com/router-for-me/CLIProxyAPI/v7`.

The v7 worktree already contained extensive unrelated and earlier backport
changes. Those changes were preserved; this batch was adapted to the existing
v7 handlers, auth manager, configuration, and usage types rather than merging
the v8 tree.

## Implemented

| Area | Community reference | v7 behavior |
| --- | --- | --- |
| Gemini API-key config | v8 config synthesizer | `gemini-api-key` entries now synthesize runtime auth records, including prefix, proxy, headers, model aliases, exclusions, priority, and model hashes. |
| Vertex API-key config | v8 config synthesizer | `vertex-api-key` entries now synthesize `vertex` auth records with aliases, proxy, headers, exclusions, and hot-reload model hashes. |
| Native Interactions | `8b9c4da2`, later Interactions fixes through `9d60b36f` | Added `POST /v1beta/interactions`, `interactions-api-key`, `gemini-interactions` provider/executor, management key CRUD, streaming SSE, agent requests, usage parsing, and Gemini/Interactions translation. |
| Cross-protocol Interactions | `8b9c4da2`, `be929f07`, `f1697119`, `65864c04`, `9d60b36f` | Native Interactions credentials support OpenAI Chat, OpenAI Responses, Claude, and Gemini entry protocols through source -> Gemini -> Interactions translation and the reverse response path. Unsupported protocols exclude the native-only provider. |
| Stream integrity | `aeed9715` | Gemini/Vertex streams retain synthetic filter frames until a subsequent valid frame; scanner errors suppress those pending frames and surface truncation. |
| Vertex Imagen | `e049c336` | Imagen requests translate source protocols to Gemini before building `instances[].prompt`, use bounded response reads, apply payload rules after conversion, and serve stream requests with a single-response fallback. |
| Retry hints | `ed1c23f9` | Gemini/Vertex 429 errors honor HTTP `Retry-After` and Google `RetryInfo`/quota-reset hints. |
| Tool and finish semantics | `2b7af40e`, `dd866f6c`, `5ece0cde`, `5621004e`, `07290e18` | Parameterless Claude tool calls emit `{}`, omitted Gemini tool args become `{}`, empty finish reasons do not terminate Claude streams, `MAX_TOKENS` is preserved, and OpenAI reports `length`. |
| Schema compatibility | `cad3ae5d`, `c9e6e2e3`, `be39c4d5`, `65ba7863` | Preserved literal schema property names, normalized tuple/non-object array items, handled uppercase object placeholders, stripped unsupported object/array keywords, and escaped backslashes in generated GJSON paths. |
| Models | `c1040cc0`, `88ef67a1`, `8a8c2343` | Gemini 4 completion caps are 65,536 tokens; Vertex Gemini 4 Neon and Antigravity Gemini 4 Neon XHigh were added. |
| Documentation | v8 README/config | Added Gemini/Interactions capability notes and API-key examples to the three READMEs and `config.example.yaml`. |

### Continued Gemini backport batch

| Area | Community reference | v7 behavior |
| --- | --- | --- |
| Interactions thinking | v8 thinking providers | Added an Interactions thinking provider for Gemini, Vertex, Antigravity, Gemini CLI, and native Interactions. Level, budget-to-level conversion, `none`, and summary preservation are supported. |
| OpenAI Chat to Gemini request fidelity | v8 Gemini/OpenAI translator | Added token limits, structured output, image/video data URLs, PDF/file input, input audio, assistant reasoning content, and unsendable-turn filtering. |
| Vertex configuration | v8 Vertex compatibility config | Added `interactions`, `open-api`, `open-api-location`, display-name/force-mapping/OpenAPI/thinking model fields, management PATCH support, and model registration. |
| Vertex native Interactions | v8 Vertex executor | Added `/v1beta1/interactions`, project/location interactions paths, `alt=sse`, API-key and service-account authentication. |
| Vertex OpenAPI/MaaS | v8 Vertex OpenAPI executor | Added partner/MaaS model routing through the existing OpenAI-compatible executor, with explicit and inferred publisher/location handling. |
| Gemini turn integrity | v8 content-turn normalization | Leading/trailing user turns are normalized, trailing thought-only model turns are removed, final function responses are retained, and Imagen is excluded. |
| Zero-output protection | v8 Gemini zero-output guard | Malformed/empty terminal responses now fail over without cooling credentials, for both streaming and non-streaming requests. |
| Responses request translation | v8 Gemini/OpenAI Responses translator | Added namespace-aware tools, custom tools, client `tool_search`, additional/discovered tools, tool choice, video/file/audio inputs, structured output, developer reminders, custom tool replay, and function-response media. |
| Responses response translation | v8 Gemini/OpenAI Responses translator | Added image generation output, `web_search_call` lifecycle with late-grounding buffering, URL citations, tool-search restoration, namespace/custom tool calls, and request/model identity preservation. |
| Claude tool round-trip | v8 Gemini/Claude translators | Preserved tool IDs, `is_error`, nested tool-result images, thinking signatures, non-stream signature blocks, and tool-use IDs. |
| Interactions cross-provider bridge | v8 Interactions translators | Reused `Interactions -> Gemini -> target` composition to route Interactions requests to OpenAI Chat, Claude, and Codex, with reverse stream/non-stream response conversion. |

### Responses signature and streaming continuation

| Area | Community reference | v7 behavior |
| --- | --- | --- |
| Gemini Responses signature carriers | v8 signature carrier and trailing signature translators | Added explicit reasoning carriers for text and function-call signatures. Request replay rebinds carriers to adjacent messages or tool calls, preserving multiple ordered text signatures. |
| Multi-message Responses ordering | v8 sequential output state machine | Text -> function call -> text now produces three ordered output items in both streaming and non-streaming responses. Adjacent model text turns are coalesced on request replay. |
| Vertex streaming partial arguments | v8 `vertex_partial_args` and Responses assembler | Vertex `partialArgs` fragments now stay on one tool item, support JSON paths, string concatenation, numbers, booleans, nulls, structs/lists, and emit one completed arguments payload. Interrupted or replaced partial calls do not fabricate completion. |
| Apply-patch identity | v8 apply-patch bridge behavior | Custom `apply_patch` tools now round-trip as `custom_tool_call`, preserve patch input text, and replay through Gemini function-call arguments without losing identity. |
| Apply-patch lifecycle and failure | v8 apply-patch bridge validation | Added `custom_tool_call_input.done`, strict single-string `input` validation with duplicate/trailing-field rejection, streamed `response.failed` with `invalid_tool_arguments`, and non-stream HTTP 400 propagation through Gemini, Vertex, and Gemini CLI executors. |

### Community `origin/dev` follow-up

Added from the 2026-11-24 `origin/dev` commits after v8.1.2:

| Area | Community commit | v7 behavior |
| --- | --- | --- |
| Snake-case Gemini signatures | `7be2a678` | Signature sanitization now recognizes `function_call` and `function_response`, including nested `thoughtSignature` and `thought_signature` fields. |
| Multipart Interactions user turns | `9e19ffd3` | Adjacent pure-user Gemini contents produced from multipart Interactions input are merged into one turn while preserving part order. |
| Claude generation constraints | `62c419e0`, `32842348` | Claude `max_tokens` is preserved verbatim, including `0` and large Gemini 4 long-decode values; non-empty `stop_sequences` and `output_config.format` JSON schemas now map to Gemini. |
| Claude/Interactions stop status | `237fa0e4` | Bridged Claude terminal reasons now map `tool_use` to `requires_action` and `max_tokens`/context overflow to `incomplete`. |
| Null OpenAI finish reasons | `3dc07c08` | Null/empty OpenAI `finish_reason` values no longer terminate an interaction step early through the bridge. |
| Empty Responses tool arguments | `927ed398` | OpenAI Responses function calls with omitted or empty arguments now default to the valid string `{}` when translated to Chat Completions. |
| Antigravity CountTokens validation | `9bce4825` | HTTP 200 CountTokens responses now require a JSON object with a non-negative integer `totalTokens`; empty, HTML, malformed, in-band-error, fractional, negative, and overflowing bodies return 502 instead of a fake zero count. |

The same audit verified that the local v7 Codex WebSocket stream already handles nil auth and that its selector already scopes LCP by provider. The Meta executor, plugin host, and Claude advisor modules from v8 `origin/dev` do not exist in this v7 tree, so their patches were not copied without an owning subsystem.

## Verification

Passed:

- `go test ./... -count=1`
- `go vet ./internal/... ./sdk/...`
- `go test -race ./internal/translator/gemini/openai/responses ./internal/translator/gemini/claude ./internal/translator/interactionsbridge ./internal/translator/gemini/interactions ./internal/runtime/executor ./internal/runtime/executor/helps ./internal/util ./sdk/api/handlers/gemini ./sdk/cliproxy/auth -count=1`
- `git diff --check`
- `jq empty internal/registry/models/models.json`

New regression coverage includes native Interactions and regular-Gemini fallback, OpenAI/Claude/Codex-compatible translation over Interactions, namespace/custom/tool-search round trips, late web-search grounding, URL citations, multimodal Responses input, Claude error/media tool results, thinking signatures, schema handling, Imagen conversion, stream integrity, retry hints, and finish-reason mapping.

## Production release

- Version: `v7.1.40-266-g8514c0f4-dirty`
- Commit label: `8514c0f4`
- Go server SHA-256: `3752aa2f8cf4687e97c2c3a07722783c54665a07af2450de75a9dafd205ee5bd`
- Service: `cpa` active/enabled, `/readyz` passed
- Deployment duration: 36 seconds (final worktree build)
- Rollback: not triggered
- Worktree: remains intentionally dirty with this and earlier uncommitted changes

### Continued production release

- Version: `v7.1.40-266-g8514c0f4-dirty`
- Commit label: `8514c0f4`
- Go server SHA-256: `81cb604f04bc304b4e652106af1aa7cdf60a91a9be6ee3b5bf7a7e77a9c6cd49`
- Service: `cpa` active/enabled, `/readyz` passed
- Deployment duration: 48 seconds
- Rollback: not triggered
- Worktree: remains intentionally dirty with these and earlier uncommitted changes

### Signature and partial-args production release

- Version: `v7.1.40-266-g8514c0f4-dirty`
- Commit label: `8514c0f4`
- Go server SHA-256: `2839f356e3448cfe020e44ce31b75e1d68479624fe5e7eb8b180fab7db569577`
- Service: `cpa` active/enabled, `/readyz` passed
- Deployment duration: 55 seconds
- Rollback: not triggered
- Worktree: remains intentionally dirty with these and earlier uncommitted changes

### Apply-patch validation production release

- Version: `v7.1.40-266-g8514c0f4-dirty`
- Commit label: `8514c0f4`
- Go server SHA-256: `fef62523e438f34610d50cae54ab6284c8c59a5d4950cbd59eea0965af8b0f4d`
- Service: `cpa` active/enabled, `/readyz` passed
- Deployment duration: 53 seconds
- Rollback: not triggered
- Worktree: remains intentionally dirty with these and earlier uncommitted changes

### Community dev-follow-up production release

- Version: `v7.1.40-266-g8514c0f4-dirty`
- Commit label: `8514c0f4`
- Go server SHA-256: `f709726535cfa57bc41155bcc563fd682a5d0d0384598b6fd7b26bc26291afb4`
- Service: `cpa` active/enabled, `/readyz` passed
- Deployment duration: 70 seconds
- Rollback: not triggered
- Worktree: remains intentionally dirty with these and earlier uncommitted changes

### Whole-project dev audit production release

- Version: `v7.1.40-266-g8514c0f4-dirty`
- Commit label: `8514c0f4`
- Go server SHA-256: `84df4461438d419b2f6fb6d2f3bdb31692a3ba424f0a7660b72c27082f7a48d6`
- Service: `cpa` active/enabled, `/readyz` passed
- Deployment duration: 43 seconds
- Rollback: not triggered
- Worktree: remains intentionally dirty with these and earlier uncommitted changes

