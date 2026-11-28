# Structured output without native JSON Schema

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

The two supported strategies are:

* `native_json_schema`: send the schema in the provider's native response format.
* `terminal_tool`: do not send a native response format. Register a synthetic
  `submit_translation` tool whose arguments have the final result's schema.
  Lookup tools may run first, then the model must submit exactly one final result.

This works with a tool-capable model that lacks native JSON Schema output.
It does **not** make a model without tool calling support tool calls, nor guarantee
that tool arguments are valid or semantically correct.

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

There is no automatic model switching or output-strategy downgrade. Use an explicit
strategy based on provider capability. Live smoke tests disable repairs and
network retries to preserve their strict request budget.
