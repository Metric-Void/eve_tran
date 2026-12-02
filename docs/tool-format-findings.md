# Native-schema and tool-call compatibility investigation

## Observed production failure

The model returned HTTP 200, `finish_reason: stop`, and final JSON with empty or
dummy `text`. Its returned reasoning discussed a lookup, but the wire response
had no `tool_calls`. Validation correctly rejected the final result. That alone
did not establish *why* tool generation stopped; the format constraint needed
direct testing.

## Controlled direct test — 2026-12-02

Target: `deepseek/deepseek-v4.1-flash-1017`, OpenRouter provider **Sail Research**,
pinned route `sail-research/fp4/us`, with fallback disabled.
Metadata advertised `tools`, `tool_choice`, `response_format`, and
`structured_outputs`. These are independent flags, not proof that the endpoint
supports their simultaneous use.

Used a synthetic dictionary key whose English name was withheld until a tool
result. The system explicitly required `search_terms` before answering.
No private glossary/source messages or real tool execution were involved.
Raw HTTP requests bypassed both Eino and our application.
Each generation allowed 2,048 output tokens; there were seven requests total,
including one rejected with HTTP 400. No retries or alternative models/routes.

| Request configuration | Observed response |
| --- | --- |
| No native schema, automatic tool choice, reasoning enabled | Real `search_terms` call; `finish_reason: tool_calls` |
| Native schema, automatic tool choice, reasoning enabled | Empty `text`, final JSON, no tool call |
| No native schema, forced `search_terms`, reasoning enabled | Real `search_terms` call |
| Native schema plus forced `search_terms` | HTTP 400; worker rejected input/parameters |
| No native schema, automatic tool choice, reasoning disabled | Real `search_terms` call |
| Native schema, automatic tool choice, reasoning disabled | Dummy `text: probe-731`, no tool call |
| Native schema applied only after a real tool result, tools removed | Correct final `text: Silver Orchard` |

The direct cases used roughly 331–517 prompt tokens, so context exhaustion
cannot explain this reproduction. The six successful responses reported a
combined cost of USD 0.000078914; the rejected response reported no usage.
This is reported usage, not a general billing guarantee.

## Conclusion

For this tested route, applying native translation JSON schema during tool
selection interferes with actual tool generation. The missing function call is
already missing in the raw upstream response, so the SDK/parser/dispatcher
cannot recover or execute it. This is a reproducible format/tool compatibility
problem, not evidence that the model randomly forgot to translate.

This does **not** prove that every provider/model rejects native schema with
tools, or identify whether the underlying implementation is the provider worker,
constrained decoder, or router integration.

At investigation time, the app attached its native response format to the model
used in lookup rounds. The implementation now separates unconstrained
tool-selection rounds from the schema-constrained final turn, with explicit
budgets and wire-format tests for OpenAI, OpenRouter, and Anthropic adapters.
Lookups remain optional: locally valid direct JSON returns without another call.
Prose/invalid direct output triggers one schema-only finalization without
consuming a repair attempt. Exhausting lookup budgets also closes exploration
before native finalization. Tool-less requests use native schema immediately.
Independent capability flags are insufficient to choose a combined mode safely.

The existing `terminal_tool` strategy avoids that combination by using function
arguments for final output:

```yaml
llm:
  output_strategy: terminal_tool
```

The Go/Eino end-to-end control sent both `search_terms` and
`submit_translation`, without `response_format`, but its provider request was
blocked by HTTP 429: `limit_source: upstream_provider_shared_pool`,
`provider_error_code: ttft_deadline_guard`, and `Retry-After: 180`.
No tool round trip completed in that control; it is not counted as a successful
live verification of the workaround. No fallback provider or repeated retry loop
was used. The separate direct first-tool / schema-final control above did pass.

Repairs can help malformed output but do not correct this protocol conflict.
Do not parse tool intentions or translations out of returned reasoning.
Do not relax protected-content or nonempty-text validation.

## Reproduction

`experiments/retrieval/tool_format_probe.py` performs the direct comparison;
`TestTerminalToolRouteLiveProbe` is the gated, two-request Go/Eino control.
See [probe commands](../experiments/retrieval/README.md#tool-calls-versus-native-json-schema-can-incur-charges).
Raw redacted reports remain in ignored `.cache/`, not in Git.
No model, routing, or deployment configuration was changed. Native-schema
phase separation is automatic when using that strategy.

## Implementation live check — 2026-12-02

The Go/Eino native two-phase control completed one real `search_terms` lookup
and one schema-only finalization on the same pinned route. It returned a valid
English translation containing the synthetic name **Silver Orchard**; wire
capture confirmed no request combined callable tools with native schema.
The first check was rejected for two parallel lookups against a one-call test
budget. After clarifying the synthetic prompt to require exactly one lookup,
the two-request round trip completed. Its initial exact-name assertion was too
narrow: the app correctly translated the entire source sentence, not only the
embedded name. The assertion now allows that surrounding translated prose.
