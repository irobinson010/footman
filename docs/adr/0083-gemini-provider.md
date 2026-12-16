# 0083. Gemini provider: REST streaming, function calling and Google Search grounding

- Status: Proposed
- Date: 2026-12-13
- Implements: issue #204; the Gemini entry of ADR-0004's four providers
- Related: 0044 (provider-side web search, `ai.web_search`), 0078 (the search plugin and `Tool.WebSearch`), 0015 and 0047 (untrusted content), 0051 (Claude's provider options), 0052 (short-term memory and `Raw`)

## Context
ADR-0004 keeps four providers, and only Claude is built. Gemini is the one owners ask for when they already have a Google key, want a large free tier, or prefer a different model family. It must fit what the core already does for Claude: stream the reply, call Footman's tools, answer current-information questions with the provider's own web search (ADR-0044), report usage for `ai.budget`, and stop at once when the request is cancelled.

Gemini's API has three traits that shape the design: the key is often shown in examples as a `?key=` query parameter, which ends up in proxy logs, error values and shell history; function calls carry no ids; and Gemini 3 models return an opaque `thoughtSignature` on a function call that must be sent back unchanged, or the next call fails.

## Decision

### 1. Plain `net/http`, no SDK
The package is `internal/llm/gemini`. The official Go SDK (`google.golang.org/genai`, Apache-2.0) is not used: it pulls in Google's auth, gRPC and cloud-metadata dependency tree for two REST calls, while the repo's other network code (the web search plugin, Email) uses the standard library. The provider posts to `POST {base}/v1beta/models/{model}:streamGenerateContent?alt=sse` and reads the server-sent events itself (one source file and one test file). `ai.providers.gemini.url` overrides the host, as the tests do with `httptest`.

### 2. The key
`ai.providers.gemini.api_key = "keychain:gemini"` (the setup flow already stores a key under the provider's name). It is resolved from the keychain when a request is made, kept in memory for five minutes as the Claude provider does, and dropped when the API refuses it (401, 403, or a 400 whose reason is `API_KEY_INVALID`). **It is sent only in the `x-goog-api-key` header, never as a `key=` query parameter**, so it is never part of a URL that a transport error, a proxy or a log could echo. Errors are built from the status and Google's `error.message` only; an error from the transport is checked for the key and the key is replaced by `[key]` if it is there. Nothing logs it.

### 3. Streaming and replies
Each SSE chunk's text parts become `TextDelta` events and each `functionCall` part a `ToolCallEvent`. Usage (cumulative in every chunk, so the last wins) fills `llm.Usage`: `InputTokens` is the prompt without the cached part, plus tokens that tool use added; `CacheReadTokens` is the cached part; `OutputTokens` is the answer plus the thinking tokens, which are billed as output. This is what `llm.Metered` hands to the tracker that `ai.budget` accounting reads.

Stop reasons: `STOP` is `StopEnd`, or `StopToolUse` when the reply held a function call; `MAX_TOKENS` is `StopMaxTokens`. Any other finish (`SAFETY`, `RECITATION`, a malformed call), a blocked prompt, an error event, or a stream that ends without a finish reason is an error, after the text already streamed; a half answer is never presented as complete. The tokens of a reply that stopped early were still spent, so a stopped reply's error is an `llm.UsageError` carrying the usage reported so far; `llm.Metered` records it (once) as it records a `Done` event's, and `llm.Collect` puts it in the reply. Any provider can return a `UsageError` when it knows the partial usage; a stream that fails without one records nothing. Retries: a 429 or 5xx before the reply starts is retried twice with a doubling wait (500 ms first); nothing is retried once the reply has started, and a 4xx other than 429 never is. The wait for the response headers is bounded (60 s); a streaming reply is bounded by the context only.

### 4. Function calling
Tools go in as `functionDeclarations` with the JSON Schema in `parametersJsonSchema` (full JSON Schema, no conversion). Gemini gives no call ids, so the provider makes `call_1`, `call_2`, ... per reply and sends them back as `functionResponse.id`. A `functionResponse` needs the function's *name*, which `llm.Message` does not carry, so it is looked up from the call the id belongs to earlier in the conversation; a tool result with no matching call is an error. Consecutive tool results become one user turn, as parallel calls require. A failed tool's output goes in `response.error`, a successful one's in `response.output`.

When any part of a reply carries a `thoughtSignature`, the reply's parts are returned as `Done.Raw` and replayed verbatim on the next call (`Message.Raw`, ADR-0044/0052). Replies without one use the ordinary text and tool-call path. Thought summaries are never requested and are dropped if sent.

### 5. Google Search grounding is `ai.web_search`
When `Request.WebSearch` is set, the request carries `{"googleSearch": {}}`, and Google runs the searches itself, as Anthropic does for Claude (ADR-0044). Nothing is executed by Footman. The reply's `groundingMetadata` supplies:
- `Done.Sources`: the `groundingChunks` pages, `http` and `https` only, each once, at most ten;
- `Usage.WebSearches`: the number of distinct `webSearchQueries`;
- `Done.Untrusted = true`, so the core marks the task untrusted (ADR-0015, ADR-0047), exactly as for Claude's search: afterwards an Act, Outward or Destructive tool asks first.

`Caps.WebSearch` is true when grounding can be offered, so the core's existing rule (ADR-0078 section 1) applies unchanged: with `ai.web_search` on and the gate letting a Read through, the core leaves out every tool flagged `web_search = true`, such as the web search plugin's, and the provider's search is the one way to search. With `ai.web_search` off, the plugin's tools are offered like any other. No core change is needed.

**Models.** Only the Gemini 3 family accepts `googleSearch` in the same request as function declarations; 2.x models answer 400. So `Caps.WebSearch` is true only when the configured model is Gemini 3 or later, which makes the plugin the search on a 2.x model. A per-request `Model` that differs from the configured one is handled in the request: on a model that cannot mix them, grounding is added only to a request with no tools. The default model is `gemini-3-flash-preview`, fast and cheap for spoken replies; model names are the owner's to change (`ai.providers.gemini.model`) and a preview name may need updating when Google retires it.

### 6. Config and the settings page
No new keys: `ai.provider = "gemini"`, `ai.providers.gemini.api_key`, `.model` and `.url` use the existing `ai.providers.*` patterns, so the settings page (which lists settings from the schema) shows them without change, and `ai.budget.gemini.*` is accepted by the existing `ai.budget.*` patterns. `effort` is ignored. Per the rule for `ai.providers.` and `ai.budget.` keys, none can be set by voice. The daemon builds the provider like Claude's, wrapped in `llm.Metered`.

### 7. Cancellation
Each request runs under a context derived from the caller's. `Close` cancels it and closes the connection, and cancelling the caller's context ends a blocked `Recv` with `context.Canceled`; the wait for the headers ends the same way.

### 8. Not in this version
Images and audio input (`Caps.Vision` is true but the core sends none yet), context caching (`cachedContent`), thought summaries, URL context and code execution tools, Vertex AI (a different host and OAuth), grounding citations placed in the text, and a connection warm-up like Claude's.

## Consequences
- Setting `ai.provider = "gemini"` and storing a key (`footman setup`) gives streamed spoken replies, tool use and web answers through Google Search, with the same untrusted-content handling as Claude.
- Search is billed by Google per query (`Usage.WebSearches`), plus the tokens the results add; the budget accounting sees both.
- On a Gemini 2.x model, no provider search is offered with tools; the owner can install the web search plugin (ADR-0078) for it.
- Nothing needs the network or a key to test: `internal/llm/gemini` tests replay recorded-shape SSE streams from an `httptest` server and check the request shape, the key header, tool-call round trips with thought signatures, grounding results marked untrusted, errors that never hold the key, retries, and cancellation.
- Gemini's API is still moving (model names, which tools mix); the version-dependent parts are the model check in one function and the default model constant.
