# Investigating failed translations

An access log with `status: 502` only identifies the failed request. It cannot
explain an older failure retroactively. Updated versions also emit an ERROR
record named **`translation failed`**, with the same `request_id` returned in
`X-Request-ID` and the API error body.

For example:

```json
{
  "level": "ERROR",
  "msg": "translation failed",
  "request_id": "…",
  "status": 502,
  "stage": "generation",
  "driver": "openrouter",
  "model": "configured-model",
  "llm_http_status": 429,
  "llm_request_id": "upstream-request-id",
  "error": "provider's actual error message",
  "llm_error_response": "{\"error\":{\"message\":\"Rate limit exceeded\"}}",
  "generation_attempt": 1,
  "output_phase": "tool_selection",
  "finalization_attempts": 0,
  "lookup_rounds": 0,
  "tool_calls": 0,
  "repair_attempts": 0
}
```

## What to look for

- `stage`: `retrieval`, `reranking`, `tool_setup`, `generation`, `validation`,
  `tool_validation`, `tool_budget`, or `tool_lookup`.
- `error` / `error_type`: the actual SDK, validation, retrieval, or tool error.
- `llm_http_status` / `rerank_http_status`: the upstream status, distinct from
  the translator's 502/504.
- `llm_request_id` / `rerank_request_id`: upstream support/correlation IDs when
  supplied. Only selected request-ID headers are captured, never auth headers.
- `llm_error_response` / `rerank_error_response`: bounded upstream error bodies.
- `llm_response`: the last response body on a non-error HTTP status. This helps
  diagnose a provider returning HTTP 200 with malformed or unexpected content.
- `finish_reason`: e.g. `length`, refusal/filtering, or ordinary completion.
- `server_tool_calls`: cumulative server-tool call allowance consumed, separate from local
  `tool_calls`. Debug events `server_tools.request` and `server_tools.usage` show
  the remaining budget and upstream aggregate usage. See [server tools](server-tools.md).
- `server_tool_usage_requested`, `server_tool_usage_executed`,
  `server_tool_request_allowance`: numeric counters retained even when raw
  response logging is truncated. A `server_tool_budget_overrun` warning means
  an upstream batch exceeded the requested allowance; further server tools
  are disabled without discarding an otherwise usable answer.
- `model_output`: the last parsed model response, including final text/tool calls.
  A validation failure can be inspected without rerunning a paid generation.
- Generation/lookup/repair counts, `generation_duration_ms`, and timeout/cancellation
  flags distinguish output failures from exhausted budgets or network problems.

The ordinary request summary now includes `duration_ms`; the original `duration`
field remains Go's JSON duration in nanoseconds.
Public API errors stay generic. Detailed server records are not returned to clients.

## Configuration

```yaml
logging:
  provider_error_body: true
  model_output: true
  prompts: false
  max_field_bytes: 16384
```

These are the defaults. `provider_error_body` captures response previews for
failure logs, including successful HTTP responses that later fail decoding or
validation. `model_output` includes the parsed model response, and invalid rerank
results. None of these records are emitted for successful translations.

To also include effective system/user/tool messages on failures:

```yaml
logging:
  provider_error_body: true
  model_output: true
  prompts: true
  max_field_bytes: 65536
```

Each textual field is byte-capped; previews may not be complete JSON. Truncation
is marked with a corresponding `*_truncated: true`. Valid limits are 256 bytes
through 1 MiB per field. Different fields can each consume that budget.
SIGHUP reloads logging settings with the request snapshot; recreate containers
when replacing individually bind-mounted config files.

**Treat these logs as private data.** Provider error bodies may echo input even
with `prompts: false`. Known client/provider credentials and configured header
values are redacted, but redaction is not a substitute for log access controls
and retention limits. Do not put unrelated secrets in source text or prompts.
Dedicated provider reasoning fields still follow `llm.reasoning.include_in_trace`;
models may put reasoning in ordinary content, which is included as ordinary output.

Set `provider_error_body: false`, `model_output: false`, and `prompts: false`
to reduce content logging. HTTP error bodies echoed by SDK errors are then also
suppressed; local validation/error messages and metadata remain available.

For Coolify, update the image and configuration, redeploy, then filter the app's
logs by the failing request ID. There is no need to expose the debug workbench.
