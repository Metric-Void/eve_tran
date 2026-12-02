# Dictionary retrieval probes

Development-only scripts; production has no Python dependency.
See [dictionary retrieval](../../docs/dictionary-retrieval.md).

## Corpus and algorithm evaluation (no provider calls)

```sh
UV_CACHE_DIR="$PWD/.cache/uv" uv run experiments/retrieval/termbase.py \
  --export-corpus .cache/termbase-corpus.json
EVE_TRAN_DICTIONARY_CORPUS="$PWD/.cache/termbase-corpus.json" \
  go test -count=1 -run TestRealCorpusEvaluation -v ./internal/termbase
```

`termbase.py` reads the active debug SDE and latest imported glossary generation
for `--scope` (default `shared`). Pin a historical experiment explicitly with
`--sde-generation` and `--glossary-generation`. It does not load private
configuration, use vector caches, make provider calls, or write to PostgreSQL.
Corpus/report exports stay in ignored `.cache/`.

`--alias-ablation` explicitly supplies aliases from `termbase_cases.json`; it
never writes them to CSV or counts them as inferred. The actual glossary now
contains these aliases, so reproducing the original unaugmented comparison
requires pinning the earlier glossary revision.

The Go evaluator runs the production matcher; the Python algorithm is only a
prototype. Both test the reference examples and a 72-name paragraph.

Old vector/representation probes and their runtime have been removed. Historical
findings remain in Git and `docs/dictionary-retrieval-plan.md`; raw reports and
cached vectors were not deleted.

## Bounded live translation (can incur charges)

```sh
EVE_TRAN_CLIENT_KEY='<client key>' uv run experiments/retrieval/smoke.py --max-cases 3
```

This invokes the running debug API with the actual configured glossary/model.
Default: one case; maximum: three. Tools/reranking follow active configuration.
Use `--case small_ship_fleet` to check only the fleet example.
Use `--instructions "Alliance article; use a moderately formal tone."` for
request-local guidance; the configured `llm.system_prompt` remains the base policy.
Private credential-redacted traces are saved only to ignored `.cache/`.

`TestDictionaryAliasLiveSmoke` separately tests an explicitly supplied in-memory
alias fixture, without modifying real CSVs. It is opt-in via
`EVE_TRAN_DICTIONARY_LIVE_CONFIG` and `EVE_TRAN_DICTIONARY_CORPUS`, not the normal
suite. It must not be mistaken for a real-glossary or inferred-alias result.

## Tool calls versus native JSON schema (can incur charges)

```sh
uv run experiments/retrieval/tool_format_probe.py \
  --config config.yaml --env-file .env
```

This bypasses Eino and the application and calls the official OpenRouter endpoint
directly. By default it uses the configured model with generic OpenRouter routing,
not a pinned inference provider. `--provider` is an explicit historical-reproduction
option, not the default. It compares
`tool_choice: auto` / a forced function, with/without native JSON schema and
reasoning. Six first-turn requests and at most one final-turn request; each has
a 2,048-token ceiling and a 60-second timeout. There are no retries. The final
control supplies a synthetic tool result; no model-selected code is executed.
Credentials are never printed; redacted reports go to ignored `.cache/`.
Use `--max-requests` to reduce the request budget.

On 2026-12-02, the selected DeepSeek/Sail Research route returned real tool calls
without schema, empty/dummy final text with schema, and HTTP 400 for forced
tools plus schema. Disabling reasoning did not restore schema-mode tool calls.
Applying native schema only after the real tool result produced the correct final
answer. See [compatibility findings](../../docs/tool-format-findings.md).

`TestTerminalToolRouteLiveProbe` checks the existing Go/Eino translator with
generic routing and `terminal_tool`: one synthetic lookup and one final submission,
with a hard limit of two generation HTTP requests. Opt in explicitly:

```sh
EVE_TRAN_TOOL_FORMAT_LIVE_CONFIG="$PWD/config.yaml" \
EVE_TRAN_TOOL_FORMAT_ENV_FILE="$PWD/.env" \
EVE_TRAN_TOOL_FORMAT_REPORT="$PWD/.cache/tool-format-sdk.json" \
  go test -count=1 -run '^TestTerminalToolRouteLiveProbe$' -v ./internal/livetest
```

The initial, provider-pinned Go control was blocked by an upstream shared-pool 429 (`ttft_deadline_guard`,
retry hint 180 seconds). It is recorded as inconclusive, not a passing workaround.
The report confirms that the SDK request includes both tools and omits
`response_format`. Normal tests skip this live probe entirely.

The implemented native two-phase flow has a separate gated control. Use the
same variables above with `-run '^TestNativeTwoPhaseRouteLiveProbe$'` and a
distinct report path. Its hard two-request budget permits one synthetic lookup
without schema, then a schema-only final answer. It rejects any outbound request
combining native schema with callable tools.

For mixed OpenRouter server tools plus local glossary lookup probes, see
[server-tool verification](../../docs/server-tools.md#verification), including the
generic-routing matrix covering all supported engines, domain-filter
requests, direct answers, mixed tools, native finalization and repairs. All 16
passed using the configured key/model without HTTP 429. Eleven added fetch cases
also passed, including all four fetch engines and a content-dependent marker test.

## Single-character glossary regression

`TestShortGlossaryTranslationLiveRegression` checks the actual selected CSV
against an exported public SDE corpus and translates the supplied fleet-message
regression with server tools disabled/enabled. It verifies that `针` is in upfront
retrieval and the final output uses the supplied `filament` sense, preserving
the link placeholder. No example-specific aliases are injected or written:

```sh
EVE_TRAN_SHORT_GLOSSARY_LIVE_CONFIG="$PWD/../eve-tran-deploy/config.yaml" \
EVE_TRAN_SHORT_GLOSSARY_CSV="$PWD/../eve-tran-deploy/glossaries/shared.csv" \
EVE_TRAN_DICTIONARY_CORPUS="$PWD/.cache/termbase-corpus.json" \
EVE_TRAN_TOOL_FORMAT_ENV_FILE="$PWD/.env" \
EVE_TRAN_TOOL_FORMAT_REPORT="$PWD/.cache/filament-glossary-regression.json" \
  go test -count=1 -timeout 3m -run '^TestShortGlossaryTranslationLiveRegression$' -v ./internal/livetest
```

This is opt-in, can incur provider/search charges, and allows at most four
generation HTTP requests per variant. It retains the configured model/prompt/
reasoning and uses generic OpenRouter routing.
