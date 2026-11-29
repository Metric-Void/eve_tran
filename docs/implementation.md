# Implementation milestones

This is a historical implementation log. The embedding/hybrid and lexical
retrieval slices below were subsequently superseded and their runtime code was
removed. For current behavior/settings, use [architecture](architecture.md),
[dictionary retrieval](dictionary-retrieval.md), and [deployment](deployment.md).

## Initial slice

* Brief README and target architecture.
* Gin API generated from OpenAPI; Swagger UI and request validation.
* Strict YAML configuration and hashed API-key authentication.
* Atomic SIGHUP reload of configuration, CSV glossaries, and provider clients.
* Go/Eino adapters for OpenAI-compatible, OpenRouter, and Anthropic-compatible APIs.
* Automatic exact glossary candidate retrieval plus bounded `search_terms` tool.
* Native-schema and terminal-tool structured output, with local validation.
* Original-string preservation for unchanged actions; SDE-unavailable warning when
  the request has no official translation data.
* Unit and HTTP tests with no real provider credentials or billable requests.

## Compose/database/rerank slice

* Multi-stage app/test images and separate Compose app, deterministic-test, and
  opt-in live-provider profiles.
* Real PostgreSQL/pgvector integration tests with isolated schemas in a tmpfs
  test database.
* Versioned migrations, transactional/idempotent glossary imports, pinned
  scope/revision queries, lexical candidate retrieval, and pgvector cosine queries.
* Optional language-agnostic/mixed-language `slang` parsing, storage, and search;
  model context determines whether slang should be emitted.
* Disabled-by-default HTTP reranking with strict indices/scores and timeout budgets,
  shared between upfront retrieval and lookup tools.
* Credential-file support and validation against accidentally pasting a token
  into `api_key_env`.
* Optional `godotenv` startup loading beside configuration, preserving process
  environment precedence. The local OpenRouter credential was moved into a
  private ignored `.env`; configuration now references its variable name.
* Opt-in OpenRouter capability preflight and hard-bounded live smoke harness.
* LangChain-style terminal-tool structured output, optional bounded schema-repair
  feedback, and tests showing no native JSON response format is required.

## Translation-only SDE slice

* Disabled-by-default official manifest polling with ETags, release-pinned table
  and schema URLs, bounded HTTP streaming, and local JSON Schema validation.
* Temporary source-key dictionaries flatten parent names into readable context.
  PostgreSQL stores only localized names, context, lexical tokens, content hashes,
  and synchronization/version metadata—not EVE IDs, relations, or gameplay data.
* Transactional staging/activation, schema-scoped singleton synchronization,
  per-table reuse, parent-version invalidation, deletion handling, bounded expired
  release retries, and last-good preservation.
* Asynchronous startup/hourly polling, atomic generation-pinned request snapshots,
  reloadable SDE settings, and readiness that waits for enabled SDE bootstrap.
* Official and scoped glossary senses share upfront retrieval, `search_terms`,
  and optional reranking. Distinct senses are not merged on overlapping names.
* Fixture-backed client, PostgreSQL, runtime, and HTTP readiness/warning tests.

## Embedding/hybrid retrieval slice

* Independent, disabled-by-default OpenAI-compatible embedding configuration and
  bounded Eino Embedder; optional separate credential environment/file.
* Stable preprocessing and vector-space profiles covering endpoint, model,
  dimensions, prefixes, and input caps. Strict response ordering/dimension/value
  validation with no per-call retries or silent fallback.
* Scope-isolated vector caches and immutable document manifests; committed batch
  resume, unchanged-content reuse, singleton indexing, deletion handling, and
  complete-generation activation.
* Production document and query embeddings, authorized exact cosine ranking,
  lexical/semantic rank fusion, exact-name/slang boosts, and optional reranking.
* Atomic runtime SDE/index pairs: initial indexing blocks readiness/translation;
  later SDE indexing failures retain the last-good pair.
* Literal protected-content validation with the existing bounded repair policy.
* Deterministic HTTP/PostgreSQL tests for semantic retrieval, homonyms, CJK, slang,
  sparse names, tenant isolation, model/dimension changes, resume and reload.

## Verification

The opt-in debug workbench adds a separate loopback-published listener/database
profile, config-controlled embedding bootstrap, and bounded
request-local traces of retrieval/scores, messages, tool calls, validation and
reported usage. It is server-rendered without JavaScript. Tests cover authentication,
credential redaction, scope isolation, cross-origin rejection, HTML escaping,
reasoning opt-in, normal API isolation, and hybrid SQL diagnostics.
First-class provider-specific reasoning controls preserve defaults when omitted.
See [debugging](debugging.md) for operation and limitations.

Compose's race-enabled suite passes against PostgreSQL 17.12 / pgvector 0.8.7;
`go vet ./...` passes. The non-root, read-only app image was checked through
Swagger, liveness, and its container health-check command.

The embedding milestone was checked on 2026-11-28 using deterministic local HTTP
fixtures and real Compose PostgreSQL/pgvector; it did not use billable endpoints.

The full public SDE smoke passed for release `20261127T110709Z`: nine tables,
67,863 source records and 40,418 flat translation documents. Official multilingual
Raven/Jita candidates and cache reuse passed. The isolated schema was removed;
no application data or provider credentials were used. CCP's pinned URLs redirect
to content-addressed blobs, so redirects are restricted to the exact manifest
table version on the same origin.

The initially supplied OpenRouter model advertised tools but not native JSON Schema output.
Native mode is rejected by the free metadata preflight. Of two explicitly
tool-strategy generation attempts, the second (reasoning disabled) passed
structured schema/action checks but failed exact Chinese terminology assertions.
No further generation calls were made and `config.yaml` was not modified during
those live checks. Live target-language passthrough was not reached; its deterministic
tests pass. See `plan.md` for the remaining evaluation work.

On 2026-11-28, the user added `qwen/qwen3-embedding-8b` and authorized live tests.
The endpoint and credential reference were correct; local configuration was
corrected to request 1536 dimensions explicitly, add Qwen's query-instruction
format, and allow a 30-second request timeout. A first 10-second probe timed out
without headers; its billed usage is unknown. The corrected one-request batch
passed dimensions, unit norms, and three public semantic matches (Raven, Jita,
guitar). OpenRouter reported 173 input tokens and $0.00000173 for that successful
batch. No full-corpus index was started.

The newly configured `nvidia/nemotron-3-ultra-550b-a55b:free` likewise advertises
tools but not native JSON Schema; its configured strategy was corrected to
`terminal_tool`. A live translation passed structured output/action checks but
failed Chinese glossary-term assertions. A separately selected live passthrough
case passed, preserving the exact original. Two chat generation requests were
made for these checks, with no automatic retries or model fallback.

The user subsequently requested native rather than reduced embedding dimensions.
Configuration now uses `dimensions: 4096`, `send_dimensions: false`; a versioned
migration expands existing profile/cache/vector constraints from 2000 to 16000
dimensions for exact cosine scans. Wrong returned dimensions produce a warning
and error, never resizing vectors. A native-size live check passed all three
matches in 1.48 seconds, with 173 input tokens and reported cost $0.00000173.
Compose tests verify storage/search at 4096 dimensions.

The replacement chat model is `qwen/qwen3.8-flash`. Native-schema output is
advertised and was selected. Its live observed translation was
`把乌鸦级移到吉他。` for `Move the Raven to Jita.`, passing both glossary names;
exact original-string passthrough also passed. The old Nemotron harness retained
the failed assertion but not its generated text, so its exact earlier response
cannot be reconstructed. The harness now uses a fixed public glossary and supports
explicit exact-output diagnostics for those synthetic cases. Two new-model chat
requests were made; this is still only a smoke, not a reviewed quality benchmark.

The user then restored `nvidia/nemotron-3.5-lightning:free` and requested automatic
output selection and future tool-less support. `output_strategy` is now optional
(default `auto`): native schema first, final function call next, locally validated
prompt JSON last. OpenRouter uses public endpoint capabilities; other protocols
accept optional capability hints. Tool-less models retain automatic retrieval
without receiving tools or tool-choice fields. Metadata failures do not trigger
paid probes; bad translations/timeouts do not trigger model/strategy switching.

The reproduced Nemotron failure was a valid final function call containing
`{"text":"Move the Raven to Jita.","action":"translated","detected_languages":["en"]}`:
it copied English while claiming to translate. This was an instruction-following
failure, not a function-call/schema failure. The target language was then made
an explicit trusted system instruction and the input field renamed `source_text`
to distinguish it from output `text`. One bounded verification returned
`把乌鸦级运到吉他。`, passing the glossary smoke. This is a narrow observed
improvement, not proof of general translation reliability. A separately selected
passthrough case also passed: the model selected the correct unchanged action,
and local validation restored the exact original whitespace/newline as designed.
Three generation requests were made for reproduction and verification, with
no model switching, hidden repair requests, or full-corpus indexing.

## Remaining

Follow [the step-by-step plan](plan.md) for reviewed/live translation-quality
evaluation, provider compatibility checks, and deployment hardening.

The app now uses dictionary-first mention retrieval only. Three real reference
translations pass after glossary aliases were added, and the real-corpus
72-term paragraph retains all mentions under the default budget. Broader
translation quality is not established. Language classification still relies on
the configured LLM; no numerical confidence is exposed. The earlier provider and
vector findings above are historical, not supported configuration instructions.
