# Docker Compose development, testing, and deployment

## Local debugging interface

The opt-in `debug` profile starts a separate PostgreSQL database, applies migrations,
loads glossaries, and serves a server-rendered API trace workbench on
`http://127.0.0.1:8081/` (normal API/Swagger on port 8082). Embeddings follow
`embedding.enabled` in `config.yaml`. See [the debugging guide](debugging.md) for startup,
authentication, cost controls, privacy, and reasoning configuration.

## Deterministic tests

```sh
docker compose --profile test run --build --rm tests
```

This builds the Go test image, starts an isolated PostgreSQL 17 / pgvector 0.8.7
service, and runs the race-enabled Go suite. Database integration tests exercise
real SQL, migrations, scoped glossary imports, and pgvector cosine distance.
No provider credentials are mounted into this service and live tests skip.

The test database uses tmpfs, not the application's persistent database volume.
Each integration test owns a unique schema. Tests remove only those schemas;
they do not reset the application's database.

The plain host command `go test ./...` remains useful for quick unit checks, but
database integration tests skip unless `EVE_TRAN_TEST_DATABASE_URL` is supplied.
Use Compose for the complete database-backed suite.

## Opt-in OpenRouter smoke

```sh
docker compose --profile live run --build --rm live
```

This mounts `config.yaml` read-only and uses its OpenRouter model, endpoint, and
output strategy. It runs the actual Gin/runtime/Eino path with the Compose test
database and a small built-in public glossary (not private configured CSVs). Limits:

* At most two generation requests, one per synthetic test message. In auto mode,
  a public unauthenticated capability request runs during preparation and is not billable.
* At most 512 output tokens per request; the model's reasoning tokens may share
  that budget depending on the provider.
* Zero terminology tool rounds, no rerank calls, no alternative models, and no
  network retries. Output strategy is resolved from capabilities before generation.
* SDE synchronization and embedding indexing are disabled in the smoke's temporary
  configuration; it uses an isolated test schema, never the application's database.
* Reasoning is explicitly disabled for the smoke so it cannot consume the small
  token budget before the final structured translation.
* A failed first case stops the test; it does not keep spending to find a model
  that works.

The checks are translation with glossary names and exact-original passthrough
for already-target-language prose. Provider refusals, capability mismatches,
rate limits, or credit exhaustion are reported as failures, not silently bypassed.
These are smoke checks, not a quality benchmark or an exact monetary-cost cap.

Normally omit `llm.output_strategy`: OpenRouter auto mode selects native schema,
final-tool submission, or locally validated JSON as capabilities allow. For an
advanced explicit override (without changing models), run:

```sh
docker compose --profile live run --build --rm \
  -e EVE_TRAN_LIVE_OUTPUT_STRATEGY=terminal_tool live
```

Add `-e EVE_TRAN_LIVE_MAX_CASES=1` for a single translation-only check. Diagnostics
report finish reasons, known tool names, and output-token counts, never model
content or tool arguments.
To select only exact-input passthrough, use
`-e EVE_TRAN_LIVE_CASE=unchanged_target_language`; `translated` selects only the
translation case.
Add `-e EVE_TRAN_LIVE_SHOW_OUTPUT=1` to print exact input, validated output,
raw final content/tool arguments, and terminology assertions for these fixed public fixtures. This does not expose
credentials, private glossary data, or raw provider bodies.

Normal application configuration expects `llm.api_key_env` to be an environment
variable **name**, e.g. `OPENROUTER_API_KEY`. Alternatively use `api_key_file` with
a read-only secret file. For host execution, `godotenv` loads the optional `.env`
beside the configuration file once at startup; existing process variables win.
Restart after editing `.env`. Keep that file private (`chmod 600 .env`).

Compose reads the project's `.env` on the host and forwards the configured provider
variables. Containers set `EVE_TRAN_DOTENV=0`, so non-root processes need not read
the private host file. When using a separate configuration directory, pass its
environment file using Compose's `--env-file` option if necessary.

The live harness alone can adapt a token accidentally
placed in `api_key_env` in memory; it never edits the original configuration or
writes the token to a temporary file. Do not print or commit `config.yaml`.

## Application package

1. Prepare `config.yaml`, glossary files, and provider credentials. Use the
   examples as a template without overwriting an existing local configuration.
2. Set `POSTGRES_PASSWORD` to a strong URL-safe password (e.g. generated hex) and
   export the provider credential environment variables. The default database
   password exists only for local development and must not be used in deployment.
3. Run:

   ```sh
   docker compose --profile app up -d --build
   ```

4. Visit `http://127.0.0.1:8080/docs` and check `/healthz` and `/readyz`.
5. After changing configuration or glossaries:

   ```sh
   docker compose kill -s HUP app
   ```

The app runs non-root with a read-only root filesystem. Compose provides the
database URL and listening address through `EVE_TRAN_DATABASE_URL` and
`EVE_TRAN_LISTEN`. The database is not published to the host. Only loopback
publishes the HTTP port; use an approved TLS/rate-limiting ingress for remote access.

The default configuration bind mount is the current directory, read-only, so
relative glossary/secret-file paths continue to work and atomic file replacement
is visible during reload. For a deployment, set `EVE_TRAN_CONFIG_DIR` to a dedicated
directory containing only configuration, glossaries, and the necessary secret
files—not an entire source tree. The non-root user must have permission to read
those files; prefer environment credentials or deliberately managed permissions,
not world-readable tokens.

`config.yaml`, `.env`, private glossaries, and secret files are excluded from the
image build context. Provider environment variables explicitly supported by the
Compose package are `OPENROUTER_API_KEY`, `OPENAI_API_KEY`, `ANTHROPIC_API_KEY`,
`RERANK_API_KEY`, and `EMBEDDING_API_KEY`; use credential files or extend the Compose environment for
custom variable names.

Database configuration changes require restart; provider/glossary/rerank/embedding changes
can reload. Migrations run at startup under a database advisory lock. Initial
installation requires permission to create the `vector` extension and tables;
production role separation is still a hardening milestone.

See [structured output](structured-output.md) for optional capability hints for
endpoints without metadata, including native-schema-only or plain tool-less models.

## Optional reranking

```yaml
rerank:
  enabled: true
  endpoint: https://rerank.example/v1/rerank
  model: multilingual-reranker
  api_key_env: RERANK_API_KEY
  timeout: 5s
  candidate_limit: 40
  top_n: 20
```

The endpoint follows the Cohere-compatible `model`, `query`, `documents`, `top_n`
request and `results[].index` / `relevance_score` response shape. It is independent
of the translation provider; an OpenRouter chat endpoint is not a rerank endpoint.
Self-hosted endpoints may omit credentials.

Reranking runs after scope/generation filtering and before the model receives
automatic retrieval or tool results. Only returned indices select from authorized
documents; a reranker cannot inject a different user's term. Disabled mode makes
zero rerank calls. Enabled mode fails explicitly on timeout or malformed output;
there is no silent fail-open policy.

## Official translation data

Enable `sde.enabled: true` in configuration with the database enabled (Compose
supplies its URL). Defaults and download budgets appear in `config.example.yaml`.
The selected tables must have official localized names; `npcStations` is deliberately
unsupported because it contains no such field.

Startup checks for an existing translation generation, then checks the official
manifest asynchronously. Subsequent checks run hourly by default. Synchronization
uses no LLM/embedding credentials or requests, and works with the read-only runtime
filesystem: tables are streamed into transactional PostgreSQL staging, not local files.
Source IDs/relations are transient inputs for human-readable context; only flattened
translation documents and synchronization metadata are retained.

With embeddings disabled, readiness requires a configured provider, a reachable database, and—when enabled—
an initial SDE dataset. During bootstrap `/readyz` returns 503 `sde_unavailable`;
translations can use glossary data but carry `sde_grounding_unavailable`. Once
loaded, readiness reports `sde_database` and new requests omit that warning.
Later download/validation failures keep last-good data and readiness. Readiness
does not call the configured model or verify translation quality.

SDE configuration can reload through SIGHUP. Changing table selection/origin needs
a generation for that selection; previous requests retain their captured dataset.
Multiple instances elect one synchronizer per database schema; busy instances
recheck after five seconds to adopt its generation. Keep the default public HTTPS origin
unless intentionally using a trusted mirror. Historical generations are retained
until a safe pruning mechanism is implemented.

The public-download smoke is separate from the default deterministic suite:

```sh
docker compose --profile test run --build --rm -e EVE_TRAN_SDE_SMOKE=1 tests \
  go test -run '^TestSDEPublicImport$' -count=1 -v -timeout 20m ./internal/postgres
```

It uses a temporary test schema, downloads selected public tables, checks official
multilingual candidates and cache reuse, then removes that schema. It does not
load provider configuration or make model/embedding requests.

## Optional embeddings and hybrid retrieval

```yaml
embedding:
  enabled: true
  endpoint: https://embedding.example/v1/embeddings
  model: multilingual-embedding-model
  api_key_env: EMBEDDING_API_KEY
  dimensions: 1536
  send_dimensions: false
  document_prefix: ""
  query_prefix: ""
```

Use the full OpenAI-compatible embeddings URL, not the chat completion endpoint.
This provider/model/credential is independent of chat and rerank. A chat model
or Anthropic chat endpoint is not an embedding model. Self-hosted embeddings may
omit credentials. Configure `send_dimensions: true` only if the endpoint supports
the `dimensions` parameter; response lengths must always match `dimensions`
(1–16000 for exact pgvector scans). Models requiring `passage: ` / `query: ` prefixes can configure them
separately. See all budgets in `config.example.yaml`.

Verified Qwen3 Embedding 8B/OpenRouter settings (small live smoke, 2026-11-28):

```yaml
embedding:
  enabled: true
  endpoint: https://openrouter.ai/api/v1/embeddings
  model: qwen/qwen3-embedding-8b
  api_key_env: OPENROUTER_API_KEY
  dimensions: 4096
  send_dimensions: false
  timeout: 30s
  document_prefix: ""
  query_prefix: "Instruct: Retrieve terminology entries matching the meaning and context of the query.\nQuery: "
```

Qwen's native size is 4096. Keep the expected size at 4096 and omit the optional
`dimensions` parameter for native output. A response-size mismatch logs a warning
with configured/returned counts and rejects the vectors, never silently resizing
them. Explicit reduction remains available only when deliberately requested and
supported by the provider.
The earlier reduced-size probe took about 20 seconds; the later native-size
probe took 1.48 seconds. Keep a timeout that tolerates route variation. The old
application 2000-dimension cap was removed via a migration: pgvector's ANN
`vector` index limit is separate from its larger exact-scan storage limit.
For standalone app
startup, supply PostgreSQL configuration/a URL; Compose supplies its URL even if
`database.enabled` is false in the file.

For a one-request embedding check without starting PostgreSQL or any corpus
indexer, run on the host:

```sh
EVE_TRAN_LIVE_EMBEDDING_CONFIG="$PWD/config.yaml" \
  go test -v -count=1 -run '^TestConfiguredEmbedding$' -timeout 45s ./internal/livetest
```

This loads the optional adjacent `.env`, sends six short public synthetic inputs
in one batch, checks dimensions/unit norms and three semantic matches, and prints
only scores and provider-reported usage/cost. It does not call the chat model.
Normal tests skip it.

**Enabling embeddings can incur significant costs and transmits private glossary
content to that provider.** Bootstrap covers the selected SDE corpus (currently
about 40,000 documents) and every configured merged glossary scope, not just the
first request's scope. Batches and cache reuse are scope-isolated; shared content
may therefore be embedded again for each user's merged view. Review provider
retention and billing before enabling. Embeddings were initially left disabled;
the later user-authorized model smoke did not start full-corpus indexing.

Document input is deterministic, rune-capped text. Each request contains at most
`batch_size` inputs; each indexing pass is limited by `max_batches` and
`index_timeout`. These are **per-pass bounds, not a lifetime spending cap**.
Incomplete/busy indexing rechecks within five seconds; failed indexing retries
on `poll_interval` (default one minute). Each successful batch is cached and reused
after restart. An interrupted HTTP request can have been billed even without a
committed response; exactly-once provider billing is not guaranteed.

The initial complete index is required by both `/readyz` and `/v1/translate`;
otherwise they return 503 `embedding_unavailable` (or `sde_unavailable` before
initial SDE download on readiness). Modes are `hybrid_sde_database` or
`hybrid_glossary_database`. Readiness makes no model/embedding requests itself.
Every upfront or tool search embeds its query, fuses authorized lexical/vector
candidates, then optionally reranks them. Query failures are explicit, never
silent lexical fallbacks.

SIGHUP can change embedding settings. Model/dimensions/preprocessing/endpoint or
prefix changes create a new profile; only matching profile/scope/content hashes
are reused. Do not change model weights behind the same model identifier without
changing its identifier or endpoint to invalidate old vectors. During subsequent
SDE updates, the old complete SDE/index pair remains available until new vectors
are ready. Glossary/profile changes without a compatible manifest temporarily
block requests rather than mixing generations.

## Current limits

The database materializes glossary and optional SDE translation generations and
supports lexical/vector queries. Integration tests use deterministic local HTTP
embedding fixtures. Small Qwen/OpenRouter live smokes verified reduced and native
4096 dimensions and semantic matches, not full-corpus retrieval quality. Nemotron
failed the terminology smoke; the replacement Qwen3.8 Flash passed the two public
translation/passthrough cases, not a broad quality benchmark. Semantic cosine ranking is exact over authorized
vectors, not yet ANN-tuned. With both SDE and embeddings disabled, readiness
reports `glossary_database` or `glossary_only`; translations without SDE data
retain the SDE-unavailable warning.

Do not use `docker compose down -v` as a test-cleanup command: it would also delete
the application's persistent volume. Stop only test services when finished:

```sh
docker compose --profile test stop db-test
```
