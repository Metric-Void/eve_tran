# Automatic structured output and tool-less models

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

* `native_json_schema`: send the schema in the provider's native response format.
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

`output_repair_attempts` defaults to **0** to avoid unexpected cost; valid values
are 0–2. If enabled, malformed/missing output or multiple final submissions receive
bounded correction feedback. Repair requests cannot perform additional lookups.
Both strategies use the same validation. Unknown tools, truncated generation, and
provider/network failures are not silently retried as schema repairs.

Total model generations are bounded by:

```text
1 + max_tool_rounds + output_repair_attempts
```

Live smoke tests disable repairs and network retries to preserve their strict
generation budget. Explicit diagnostics can retain the raw final content/tool
arguments for fixed public fixtures; private production text is never logged.
