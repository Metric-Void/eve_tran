# Automatic structured output and tool-less models

Optional [OpenRouter server tools](server-tools.md) run only during exploration,
never alongside native schema or during output repairs.

**Known route-specific limitation:** independent support for native schema and
tools does not guarantee support for using both in the same request. Direct tests
on DeepSeek/Sail Research reproduced suppressed tool calls with native schema.
See [the controlled compatibility investigation](tool-format-findings.md).

Normally omit `llm.output_strategy`. It defaults to `auto`, preferring:

1. `native_json_schema` when available.
2. `terminal_tool` when native schema is unavailable but tools are supported.
3. `prompt_json` when neither is available: request JSON and validate it locally.
   This mode logs a warning because the provider does not enforce the schema.

OpenRouter's public endpoint metadata is fetched once when preparing/reloading
the provider. Selection uses eligible live endpoints and respects provider
`only`/`ignore` filters. No paid trial generation is needed. Metadata failures
fail preparation rather than guessing; an existing runtime survives failed reloads.
There is no automatic model switching or retry/downgrade after a bad translation,
timeout, rate limit, or authentication error.

Other OpenAI/Anthropic-compatible endpoints have no standard capability discovery
API. Auto mode assumes native schema plus tools unless optional hints say otherwise:

```yaml
llm:
  capabilities:
    native_json_schema: true
    tool_calling: false
```

Set both to `false` for a plain-text-only model. No tools or tool-choice parameters
are sent to tool-less models, but automatic scoped retrieval still supplies context
before generation. `forced_tool_choice: false` can describe tool-capable endpoints
that cannot force a named final function. Complete native/tool hints also let an
OpenRouter deployment bypass public discovery if needed.

Explicit output strategies remain available as advanced overrides, not required
configuration.

The model/provider, not the lookup tool, is what may lack native structured output.
LangChain calls the workaround
[`ToolStrategy`](https://docs.langchain.com/oss/python/langchain/structured-output).
Eino exposes the required schemas, tool binding, and forced-tool selection; this
application implements the final submission/validation loop.

```yaml
llm:
  output_strategy: terminal_tool
  output_repair_attempts: 1
```

The structured strategies are:

* `native_json_schema`: optional lookup rounds run without native response format.
  A direct JSON result that passes all local checks is returned immediately.
  Otherwise, close tool exploration and request the final translation with native
  schema and no callable tools. When lookups are disabled or unsupported, use
  native schema from the first request.
* `terminal_tool`: do not send a native response format. Register a synthetic
  `submit_translation` tool whose arguments have the final result's schema.
  Lookup tools may run first, then the model must submit exactly one final result.
* `prompt_json`: send the JSON schema as a prompt instruction without provider
  schema/tool fields. Reject invalid JSON, unknown fields, and invalid actions
  locally; do not extract an answer from arbitrary prose or Markdown.

“Terminal” means **final submission**, not a shell, terminal window, or system
command. For example, the model returns a function call named
`submit_translation` with arguments
`{"text":"把乌鸦级移到吉他。","action":"translated","detected_languages":["en"]}`.
The application validates those arguments and returns the result; no shell
command runs. Native schema mode returns the same fields without this synthetic
final function call.

This works with a tool-capable model that lacks native JSON Schema output.
It does **not** make a model without tool calling support tool calls, nor guarantee
that tool arguments are valid or semantically correct.
It is a protocol compatibility choice, not an explanation of terminology quality.
The tested Nemotron routes advertised tools but not native JSON Schema; the later
configured `qwen/qwen3.8-flash` advertises native schema support and passed the
small live smoke with `native_json_schema`.

Every result is validated locally, including required fields, actions, language
tags, and original-string preservation. Lookup authorization and budgets still
apply. At the lookup budget boundary, only final output is allowed.

`output_repair_attempts` defaults to **0** to avoid unexpected cost. Any positive
count is accepted; `-1` removes the attempt limit. If enabled, malformed/missing
output or multiple final submissions receive correction feedback.
Repair requests cannot perform additional lookups.
Native-schema finalization is a normal protocol step, not a repair: it can add
one generation even when `output_repair_attempts: 0`. It retains the original
source, authorized terminology, and completed tool results; a prose draft is not
used as a replacement for the source. Invalid finalization output can consume
the configured repair budget afterward. The same request timeout and per-call
output-token ceiling apply throughout. Logs distinguish `output_phase`,
`finalization_attempts`, and `repair_attempts`. Tool intentions in prose/reasoning
are never executed, and tools returned during schema-only finalization are rejected.

With OpenRouter server tools enabled, `terminal_tool` can also need a normal
final-submission turn: the upstream server loop may finish with all tools
disabled and return prose. The app then re-enables only `submit_translation`
without consuming a repair attempt. Server research and local lookups cannot run
on that final-submission turn.
Both strategies use the same validation. Unknown tools, truncated generation, and
provider/network failures are not silently retried as schema repairs.

## Token, tool, and repair limits

| Setting | `-1` | `0` | Positive values |
| --- | --- | --- | --- |
| `max_output_tokens` | Omit the application token cap | Invalid | Forward the requested ceiling |
| `max_tool_rounds` | Unlimited lookup rounds | Disable lookups | Maximum lookup rounds |
| `max_tool_calls` | Unlimited lookup calls | Disable lookups | Maximum lookup calls |
| `output_repair_attempts` | Unlimited repair attempts | Disable repairs | Maximum repair attempts |

There are no application upper caps or minimum positive token counts. Values
below `-1` are rejected with a setting-specific error. The two tool budgets are
independent: a finite budget still applies when the other is unlimited. Automatic
upfront dictionary matching continues even if tool calls are disabled.
`submit_translation` is an output-format submission, not a terminology lookup,
and remains available in terminal-tool mode when lookups are disabled.

`max_output_tokens: -1` omits `max_tokens` / `max_completion_tokens`, letting the
endpoint apply its own default. It does not lift provider/model limits. Native
Anthropic requires `max_tokens` and rejects omission, so configure a positive
value for that endpoint. No model-specific maximum is guessed or silently
substituted. A finite reasoning token budget must remain below a finite output
ceiling; with output `-1`, only the provider enforces that relationship.

Every request still has `llm.timeout` and respects cancellation. Unlimited loops
can incur repeated provider charges until that deadline; this is not a monetary
spending cap. HTTP/provider errors are not automatically retried.

When the round and repair budgets are both finite, total generations are at most:

```text
1 + max_tool_rounds + output_repair_attempts
```

Live smoke tests disable repairs and network retries to preserve their strict
generation budget. Explicit diagnostics can retain the raw final content/tool
arguments for fixed public fixtures; private production text is never logged.
