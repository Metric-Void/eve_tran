# Local debugging workbench

## Start

```sh
# Optional: use a separate, random local client key instead of an existing API key.
export EVE_TRAN_DEBUG_API_KEY="$(openssl rand -hex 32)"
docker compose --profile debug up -d --build debug adminer
```

Open **http://127.0.0.1:8081/**. Enter the value of `EVE_TRAN_DEBUG_API_KEY`, or
an existing client API key configured in `api_keys`. This is **not** your
OpenRouter/OpenAI/provider credential. The optional debug key grants access only
to the shared glossary, exists only in the debug process environment, and is
stored in the runtime as a SHA-256 digest.

The same debug process serves:

* Workbench: `127.0.0.1:8081`.
* Normal API/Swagger: `127.0.0.1:8082/docs`.

Override ports with `EVE_TRAN_DEBUG_PORT` / `EVE_TRAN_DEBUG_API_PORT`. The debug
profile has its own `db-debug` service and persistent `postgres-debug` volume;
it does not use or clear the production database. Startup applies migrations
and imports the configured glossaries. SDE synchronization follows `sde.enabled`.
Use **Refresh status** to inspect readiness and bootstrap without a model call.
The workbench is server-rendered Go/HTML; it needs no JavaScript or external assets.

### Inspect PostgreSQL

Adminer is available only in the debug profile at **http://127.0.0.1:8083/**.
phpMyAdmin cannot manage PostgreSQL; Adminer supports it.
To add the database UI to an already running debug stack without restarting the
translator:

```sh
docker compose --profile debug up -d adminer
```

Log in with:

* System: **PostgreSQL**
* Server: **db-debug**
* Username: **eve_tran**
* Password: **local-debug-only**
* Database: **eve_tran**

These are database credentials, not client or provider API keys. Override the UI
port with `EVE_TRAN_DEBUG_DB_PORT`. No database port is published to the host.
The UI can inspect or modify all debug database scopes; it does not enforce the
translation API's per-client authorization. Keep it on localhost and be careful
with SQL edits: database contents are derived indexes, not authoritative config.

Each action requires the key again. No authentication cookies or browser storage
are used. Invalid keys, cross-origin submissions, and oversized forms are rejected
before calling a model. Existing user keys retain their original glossary scope.

Client authentication uses plain SHA-256, not HMAC. Store the hex digest in
`api_keys[].sha256` and enter the original key in the form. Explicitly configured
short test keys are accepted; use long random keys for real deployments. Hash
without a trailing newline using `printf %s 'your-key' | shasum -a 256`.
After editing `config.yaml`, reload with
`docker compose --profile debug kill -s HUP debug` or restart the service.
Authentication errors appear in a collapsible banner and preserve source text
and target language, but never echo the entered key.

## Embedding configuration

Debug mode follows `embedding.enabled` in `config.yaml`, just like the normal
service. There is no separate approval switch or debug-only override.
Set it to `true` to enable embedding bootstrap. Dictionary-first retrieval is
the default and does not make query-embedding calls or wait for that bootstrap.
Use `retrieval.mode: hybrid` for the experimental semantic pipeline.
See [dictionary retrieval](dictionary-retrieval.md) for matching and budgets.
Reload configuration with SIGHUP after editing it.

Enabling embeddings can index the entire selected SDE corpus and all configured merged glossary
scopes. It is not limited to the text entered in the workbench, and can continue
indexing in the background. Review the normal embedding budgets/provider costs
first. The former `EVE_TRAN_DEBUG_ALLOW_EMBEDDINGS` switch is no longer used.
Translation and enabled reranking can still incur charges in lexical mode when
you press **Translate & trace**; they are not automatically run by page/status loads.

Follow embedding indexing progress with `docker compose --profile debug logs -f debug`.
Each pass and batch logs `total`, `done`, `processing`, `remaining`, and `cached`,
plus committed batches and elapsed milliseconds. Counts represent unique scoped
vector inputs (not necessarily document rows); `done` includes cached inputs,
and `remaining` excludes the currently processing batch. Only committed vectors
count as done. Interrupted work stays pending for a later pass. Logs contain
counts/index identifiers, never document text or credentials.

### Local Ollama embeddings

Use Ollama's **OpenAI-compatible** endpoint, for example
`http://host.docker.internal:11434/v1/embeddings` from Docker Desktop.
`localhost` inside the debug container refers to that container, not your host.
The Ollama server must listen on an address reachable from the container.
Use the installed Ollama model name and configure its actual embedding dimensions;
do not retain a remote provider's model identifier or dimensions by accident.
Set `embedding.api_key_env: ""` and `embedding.api_key_file: ""` for a server
without authentication. No Authorization header is sent when both are empty.
An explicitly configured credential source must still be readable/nonempty.

Failures now log safe HTTP status/reason categories, connection/DNS/timeout errors,
and vector-format/dimension problems. Raw provider bodies are not logged because
they may echo private input. For detailed model-loading failures, inspect Ollama's
own server logs.

## Per-request diagnostics

Submitting the form runs the actual authenticated `/v1/translate` handler in
process, with the same body validation, scope, provider, output selection, tool
budgets, and error handling. It is not a separate mock translation implementation.
The result shows the real API status/body, then an expandable timeline:

* Pinned glossary/SDE/index generations and retrieval mode.
* Dictionary source spans, source-table provenance, matched names and fuzzy evidence.
* Visible mention/payload/work truncation, and experimental hybrid query anchors.
* Authorized retrieved entries, lexical/fusion ranks, semantic cosine similarity,
  and optional reranking scores where available.
* Query-embedding inputs, dimensions, timing and reported numeric usage.
* Exact application messages, registered tool schemas, and final-tool selection.
* Model content, tool calls/arguments/results, finish reasons and token counts.
* Provider HTTP status, numeric usage/reported costs and redacted error messages.
* Local output validation, failures, repairs and the final API result.

These are application-level prompt/messages, not a dump of HTTP authentication
headers, SDK internals or all provider-specific fields. Cosine/fusion/rerank
scores are retrieval signals, not translation-confidence scores. Costs appear
only when the provider reports them; missing cost is not a claim of zero cost.
Choose **Redacted JSON trace** for a JSON response instead of the HTML workbench.

Dictionary mode invokes reranking only when `retrieval.rerank_ambiguous` is
enabled, and only within bounded ambiguous mention groups. It never computes
a global mean across unrelated source mentions. In hybrid mode, when reranking
is enabled, all supplied candidates are scored before the output
limit is applied. Entries scoring below their arithmetic mean are discarded;
entries equal to the mean remain eligible, in descending score order, up to
`top_n`. The trace reports `mean_score` and `dropped_below_mean`. Providers must
return a score for every candidate; incomplete scores are rejected rather than
silently computing a biased mean. Without reranking, this cutoff does not apply.
This is a relative filter, not a guarantee that surviving entries are relevant.

Traces are request-local, bounded to 128 events / roughly 1 MiB, with per-event
limits and visible dropped/truncated notices. They are never written to the DB,
application logs or server files, and cannot be fetched by another request.
Known client/provider credentials are redacted, including late-learned values
and JSON-escaped strings. Responses use `no-store`, CSP, escaped HTML and
`no-referrer`. The normal API never returns trace data, even if a caller sends
an invented debug header. Content remains visible in your browser until you
close/navigate away; treat the page/export as sensitive source text.

## Sampling controls

`llm.temperature`, `llm.top_p`, and `llm.top_k` are optional YAML settings.
Omit them or set them to `null` to preserve provider defaults; explicit zero is
sent as zero. Temperature accepts 0–2 (Anthropic: 0–1), top_p accepts 0–1,
and top_k accepts nonnegative integers. Actual model support varies: the hosted
OpenAI API does not support top_k, while some OpenAI-compatible endpoints do.
Unsupported settings are not silently removed. Keep each sampling field either
in its first-class setting or legacy `extra_body`, not both. Reload with SIGHUP
after changes; active values appear in the debug status.

```yaml
llm:
  temperature: 0.2
  top_p: 0.9
  top_k: 40  # Only for models/endpoints that support it.
```

## Reasoning / thinking configuration

Omit `llm.reasoning` to retain provider defaults and legacy `extra_body` behavior.
First-class controls are provider-specific and validated; do not also configure
`reasoning`, `reasoning_effort`, `thinking` or `include_reasoning` through
`extra_body` when using first-class inference controls.

OpenRouter:

```yaml
llm:
  reasoning:
    enabled: true
    effort: low
    include_in_trace: false
```

Use `budget_tokens: 1024` **instead of** `effort` when the routed model supports
a reasoning-token budget. Controls map to OpenRouter's `reasoning.enabled`,
`reasoning.effort` or `reasoning.max_tokens`; opting into returned reasoning
also requests `include_reasoning` when inference controls are configured.
OpenAI-compatible chat endpoints use `reasoning_effort` and do not accept a
separate first-class reasoning budget. Explicit `enabled: false` maps to effort
`none` there; the selected model must support that value.

Anthropic:

```yaml
llm:
  reasoning:
    enabled: true
    budget_tokens: 1024
    include_in_trace: false
```

This maps to `thinking.type: enabled` / `thinking.budget_tokens`. A budget must be
at least 1024 and below `max_output_tokens`; use `enabled: false` to send disabled
thinking. This first version supports budget-based Anthropic thinking, not
adaptive effort controls. It avoids forcing a named tool while thinking is
enabled, as Anthropic forbids that combination.

Effort values are `none`, `minimal`, `low`, `medium`, `high`, `xhigh`; actual support
depends on the selected model/route. Unsupported provider settings fail explicitly
rather than silently disabling reasoning. Budgets must be below the total
`max_output_tokens` and leave room for the final answer. Thinking can increase
latency/cost and consume completion tokens; adjust the request timeout deliberately.

`include_in_trace: true` displays **only reasoning content returned by the
provider**. It cannot reveal unexposed internal reasoning, and some providers
return only a summary or token counts. The default hides dedicated reasoning
fields while retaining available usage counts. Nonstandard models that put
analysis directly in ordinary content will still have that ordinary content
shown as raw model output. Production API
responses never include it. Change settings in YAML and reload:

```sh
docker compose --profile debug kill -s HUP debug
```

The debug page shows active settings. Listener/enabled changes require restart.

## Stop / security boundary

```sh
docker compose --profile debug stop debug adminer db-debug
```

Do not run `down -v` to clean up: that can destroy unrelated persistent data.
Debug is disabled in the normal profile. Outside Docker, enabling `debug.enabled`
requires a literal loopback listen address by default. Compose explicitly permits
the container's non-loopback listener **only while publishing both ports on host
loopback**. Do not change those bindings, expose the workbench through ingress,
or enable `allow_non_loopback` on an untrusted network.

The automated tests use local fake providers plus real Compose PostgreSQL. Browser
checks use a disabled-provider preview config, so this milestone requires no live
model calls or embedding bootstrap.
