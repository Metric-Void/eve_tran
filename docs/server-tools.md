# OpenRouter server tools

Server tools are executed by OpenRouter, not this application. They are optional
reference tools alongside the private, locally executed `search_terms` lookup.
Automatic SDE/glossary retrieval is unchanged.

This implementation supports `openrouter:web_search`, `openrouter:web_fetch`,
and `openrouter:datetime` on the OpenRouter **Chat Completions** driver. It does not
enable arbitrary remote tools, shell commands, files, or nested model agents.
OpenRouter's feature is beta; errors are returned without model/provider fallback
or automatic retries.

## Configuration

```yaml
llm:
  driver: openrouter
  server_tools:
    enabled: true
    max_calls_per_translation: 2
    tools:
      - type: openrouter:web_search
        parameters:
          engine: exa
          max_results: 3
          max_characters: 2000
          allowed_domains:
            - eveonline.com
            - wiki.eveuniversity.org
      - type: openrouter:web_fetch
        parameters:
          engine: openrouter
          max_content_tokens: 4000
      - type: openrouter:datetime
        parameters:
          timezone: UTC
```

`enabled` defaults to `false`. The budget defaults to **2** when omitted or zero;
negative values (including `-1`) are rejected. To disable execution, set
`enabled: false`. Positive budgets above 30 can span multiple HTTP generations;
each request forwards at most 30 remaining steps to OpenRouter. This is an
allowance target, **not a strict individual-call/spend cap**: an upstream step
can contain a parallel batch of multiple calls.

The `tools` entries follow OpenRouter's `type` / `parameters` format. Unknown
types/parameters, duplicate tools, malformed parameter values, and incompatible
drivers are rejected at configuration preparation. This is an intentionally
bounded supported subset, not a passthrough for every beta tool.

### Domain filters

* **All domains:** omit both `allowed_domains` and `excluded_domains`.
* **Allowlist:** set `allowed_domains: [eveonline.com, wiki.eveuniversity.org]`.
* **Blacklist:** set `excluded_domains: [example.org, reddit.com]`.
* Exa supports both lists. Other supported engines require choosing one list.

Workspace/account restrictions still apply; omitting filters does not bypass them.
For **fetch**, use `blocked_domains` rather than `excluded_domains`. Fetch
supports `allowed_domains` and `blocked_domains` together. Omit both to allow
all domains, subject to workspace restrictions. Search filters and fetch filters
are independent: a search allowlist does not automatically restrict fetched URLs.

### Supported parameters

| Tool | Parameters |
| --- | --- |
| `openrouter:datetime` | `timezone`: IANA zone, default UTC |
| `openrouter:web_search` | `engine`, `mode`, `max_results`, `max_uses`, `max_total_results`, `search_context_size`, `max_characters`, `allowed_domains`, `excluded_domains` |
| `openrouter:web_fetch` | `engine`, `max_uses`, `max_content_tokens`, `allowed_domains`, `blocked_domains` |

Search engines: `exa` (our default), `parallel`, `perplexity`, `firecrawl`.
Fetch engines: `openrouter` (our default), `exa`, `parallel`, `firecrawl`.
The OpenRouter fetch engine has no additional fetch fee according to upstream
documentation; processing fetched content still incurs model-token charges.
`auto` and `native` are deliberately rejected: provider-native tools do not
reliably share OpenRouter's server-orchestrated step counters/limits.
We must not promise a translation-wide step budget for an uncounted execution path.
Firecrawl is rejected upstream when ZDR is enforced.

`max_results` accepts 1–25 (Perplexity: 1–20); `max_characters` accepts 1–100,000.
`max_uses` and `max_total_results` are positive integers. Context sizes are
`low`, `medium`, or `high`. Exa modes: `instant`, `fast`, `auto`, `deep-lite`,
`deep`, `deep-reasoning`. Parallel modes: `turbo`, `fast`, `basic`, `advanced`.
Other engines do not accept a `mode` in this implementation.
Fetch `max_uses` and `max_content_tokens` must be positive integers; no
application-specific upper ceiling is imposed. The total server-step allowance
is shared across search, fetch, and datetime—not a separate allowance per tool.

Consult the current upstream documentation for engine behavior and pricing:
[overview](https://openrouter.ai/docs/guides/features/server-tools),
[web search](https://openrouter.ai/docs/guides/features/server-tools/web-search),
[web fetch](https://openrouter.ai/docs/guides/features/server-tools/web-fetch),
[datetime](https://openrouter.ai/docs/guides/features/server-tools/datetime).
The public `GET /api/v1/tools` catalog lists upstream tools; appearing there
does not automatically enable a tool in this application.

## Protocol and budgets

Eino serializes our local function tools. An OpenRouter-only transport extension
appends configured server-tool declarations to that same array. It neither
replaces the glossary tool nor dispatches server-tool calls locally. OpenRouter
executes server tools internally and returns the resulting response normally.
Unexpected client-returned functions still undergo the existing local validation.

Server tools are available during optional exploration, even when local
glossary lookups are disabled. They are absent during native-schema finalization,
forced final submission, and all repair turns. Native schema and server tools
are never combined in the same request.

`llm.max_tool_calls` still counts **local glossary calls** only.
`server_tools.max_calls_per_translation` tracks a separate request-local budget.
Before each eligible generation, the application forwards the remaining server
allowance as OpenRouter's top-level `max_tool_calls`, defaults
`parallel_tool_calls` to `false` unless explicitly configured in `extra_body`,
and clamps each web tool's `max_uses` to the remaining per-request allowance.
These controls reduce overshoot but cannot turn a server-owned loop into a
strict aggregate cap. Afterward, it subtracts
the greater of reported requested/executed calls from
`usage.server_tool_use_details`; rejected attempts do not refund the budget.
Missing details mean no server activity according to OpenRouter's contract.
Negative/malformed counters fail the translation. Counts above the remaining
translation-wide allowance are recorded accurately, emit a warning, and disable
further server tools; they do **not** discard a usable provider response or
trigger a retry.
Diagnostic fields include `server_tool_usage_requested`,
`server_tool_usage_executed`, `server_tool_request_allowance`, and
`server_tool_budget_overrun`.
`extra_body` cannot override `tools`, `max_tool_calls`, or
`stop_server_tools_when`.

These are **step limits, not a dollar cap**. Searches and extra inference tokens
can incur charges. Native search is excluded precisely because its counters and
limits differ. All generations share the translation timeout.
Non-streaming responses on server-tool generations are bounded to 16 MiB while
inspecting usage; larger or unreadable responses fail without retry.

OpenRouter may force a natural-language answer with **all** tools disabled when
its internal loop stops, including our `submit_translation` function. In
`terminal_tool` mode, such an answer now starts a normal final-submission turn:
server/lookup tools are removed, `submit_translation` is re-enabled (and forced
where supported), and the complete source, glossary and exposed references are
retained. This increments `finalization_attempts`, not `repair_attempts`, and
works even when output repairs are disabled. Invalid final submissions still
use the ordinary repair policy.

### Parallel-call reproduction

A bounded direct generic-routing probe with the configured DeepSeek model sent
`max_tool_calls: 1` and requested three public searches in parallel. OpenRouter
returned HTTP 200 with `tool_calls_requested: 3`, `tool_calls_executed: 3`,
and `web_search_requests: 3`. Its public OpenAPI `StopServerToolsWhen` schema
also documents that pending tool calls execute before a final tool-disabled turn.
The earlier assumption that this field strictly bounded individual executions
was incorrect; rejecting that response caused an application-generated 502.
The regression suite covers two local lookups followed by an over-budget server
response and a successful isolated terminal submission with zero repairs.
After these fixes, all 27 generic-routing live scenarios passed again.

Debug events `server_tools.request` and `server_tools.usage` show declarations,
remaining allowance, and aggregate counters; `provider.http` includes numeric
upstream cost/usage. Failure logs include cumulative `server_tool_calls`.
`server_tools.references` records the number of exposed excerpts carried into
the next client turn.
The API translation result schema is unchanged; citations are not appended to
the translated text. Existing optional raw-response diagnostics may retain
provider-supplied annotations.
The SDK does not replay OpenRouter's hidden server-tool transcript across client
requests. Continuation retains returned assistant messages, local tool results,
and exposed URL-citation excerpts as explicitly untrusted reference data. Hidden
server-tool messages not exposed in annotations cannot be reconstructed.
This is reference assistance, not a persistent web-research session.

## Privacy and terminology

Local SDE/glossary is primary; external results are untrusted reference data.
The prompt tells the model not to search entire private messages or automatically
follow source URLs. This is **model guidance, not a technical redaction
guarantee**: OpenRouter executes the calls internally, so we cannot inspect or
approve every query before it reaches a search backend.

Only enable this for content allowed to reach those backends. Provider ZDR
does not generally impose ZDR on search engines. For strict confidentiality,
leave server tools disabled. Translation output validation, protected-content
checks, and scoped local glossary authorization remain unchanged.

## Verification

Normal tests are offline and include wire-array merging, cumulative budgets,
independent translations, server-only exploration, finalization/repair exclusion,
and configuration validation.

A separate opt-in live probe allows at most two generation requests, one
synthetic local lookup and one server-side datetime check (no web searches or
private glossary/source data):

```sh
EVE_TRAN_SERVER_TOOLS_LIVE=1 \
EVE_TRAN_TOOL_FORMAT_LIVE_CONFIG="$PWD/config.yaml" \
EVE_TRAN_TOOL_FORMAT_ENV_FILE="$PWD/.env" \
EVE_TRAN_TOOL_FORMAT_REPORT="$PWD/.cache/server-tools-sdk.json" \
  go test -count=1 -run '^TestOpenRouterServerToolsLiveProbe$' -v ./internal/livetest
```

Model generations can incur charges; reports stay outside Git. A passing test
requires the captured usage to report one server-executed tool, not merely
a model claiming it used datetime.

Live Go controls now use the selected configuration's model, credential,
sampling, and reasoning settings with **generic OpenRouter routing**: no
`provider.only`, provider order, or endpoint pin. The optional
`EVE_TRAN_TOOL_FORMAT_MODEL` override applies only to the small legacy controls,
not the matrix below. Production routing configuration is not modified.

### Full generic-routing matrix

```sh
EVE_TRAN_SERVER_TOOLS_MATRIX_LIVE=1 \
EVE_TRAN_TOOL_FORMAT_LIVE_CONFIG="$PWD/config.yaml" \
EVE_TRAN_TOOL_FORMAT_ENV_FILE="$PWD/.env" \
EVE_TRAN_TOOL_FORMAT_REPORT="$PWD/.cache/server-tools-generic-matrix.json" \
  go test -count=1 -timeout 13m -run '^TestOpenRouterServerToolsLiveMatrix$' -v ./internal/livetest
```

Twenty-seven scenarios cover disabled tools, immediate valid direct JSON with
optional local lookups, native output without tools, datetime alone, web search
with all domains / an allowlist / a blacklist, all four supported search engines,
mixed local/server tools under native and terminal output strategies, prose
finalization, and repair exclusion. Test-specific prompts and budgets are
synthetic; the configured model/key/sampling/reasoning are retained.
Fetch cases cover all four fetch engines, both domain filters, native/terminal
glossary integration, search plus fetch sharing one budget, and repair exclusion.
An additional content-dependent fetch probe reads a fresh synthetic opaque marker
from a public HTTP response and checks that the final answer contains that marker,
rather than checking the execution counter alone.
At most 48 HTTP generations total and four per case; no application retries.
Authentication/credit failures stop the matrix; individual tool/provider failures
are recorded without silently switching models.

The finalization/repair cases **explicitly inject** a prose draft and one malformed
response after real generations, while preserving the actual upstream responses
in the report. This verifies phase transitions and absence of server tools while
allowance remains; it does not claim that the provider naturally emitted malformed
schema-constrained JSON. Mixed-tool cases use a coherent synthetic navigation
beacon name, not an intentionally incorrect translation of an ordinary greeting.

For a separate public-web probe, replace `EVE_TRAN_SERVER_TOOLS_LIVE=1` with
`EVE_TRAN_SERVER_TOOLS_WEB_LIVE=1`, select
`-run '^TestOpenRouterWebSearchLiveProbe$'`, and use a separate report path.
It permits one Exa search restricted to `eveonline.com`, one result, 1,000
characters, plus one synthetic glossary lookup. It can incur search charges.

### Live findings — 2026-12-02

On `deepseek/deepseek-v4.1-flash-1017`, pinned to Sail Research
(`sail-research/fp4/us`, fallback disabled), the datetime/glossary test passed:
two HTTP generations, one reported server-executed datetime call, one local
lookup, and a valid schema-only final answer. This verifies Chat Completions
serialization and mixed local/server execution, not just a direct API example.

The initial, provider-pinned web-search probe returned HTTP 429 (`Provider returned error`,
no provider name supplied) on its first generation. No automatic retry or
provider change was attempted in that control.

The subsequent generic-routing matrix passed **16/16 scenarios** with the model
and API key selected by local `config.yaml`. It executed web searches using Exa,
Parallel, Perplexity, and Firecrawl; domain-filter requests, mixed web/glossary
execution, and both native and terminal final-output paths all completed without
HTTP 429. The verified run used 23 generation HTTP requests. This supersedes the
initial pinned-route search limitation; generic routing is not a guarantee
against future rate limits.

After adding reference-annotation continuation, both mixed web/glossary paths
(native finalization and terminal submission) were rechecked live and passed.
Wire assertions confirmed that exposed search excerpts reached the next client
turn without enabling server tools on finalization.

All ten added fetch scenarios subsequently passed on the configured model/key
with generic routing: OpenRouter, Exa, Parallel and Firecrawl engines; allowlist
and blacklist requests; mixed fetch/glossary execution under native and terminal
output; combined search/fetch execution; and fetch exclusion during repairs.
No HTTP 429 occurred. Filter checks inspect returned citation URLs when exposed;
an executed-step counter alone does not prove the backend fetched successfully.
A separate content-dependent fetch probe also passed, recovering the fresh
synthetic marker in the final answer with one reported fetch execution.
The deployment configuration's model/key/reasoning settings were also checked
with terminal fetch/glossary submission and combined search/fetch execution;
both live controls passed using generic routing.
