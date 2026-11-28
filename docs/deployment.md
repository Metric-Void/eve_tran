# Docker Compose development, testing, and deployment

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
database. Limits:

* At most two generation requests, one per synthetic test message. A public,
  unauthenticated model-capability metadata request runs first and is not billable.
* At most 512 output tokens per request; the model's reasoning tokens may share
  that budget depending on the provider.
* Zero terminology tool rounds, no rerank calls, no alternative models/output
  strategies, and no network retries.
* Reasoning is explicitly disabled for the smoke so it cannot consume the small
  token budget before the final structured translation.
* A failed first case stops the test; it does not keep spending to find a model
  that works.

The checks are translation with glossary names and exact-original passthrough
for already-target-language prose. Provider refusals, capability mismatches,
rate limits, or credit exhaustion are reported as failures, not silently bypassed.
These are smoke checks, not a quality benchmark or an exact monetary-cost cap.

When metadata says the configured output strategy is unsupported, the harness
stops before generation. To deliberately test the same model's tool-based output
instead (not an automatic fallback), run:

```sh
docker compose --profile live run --build --rm \
  -e EVE_TRAN_LIVE_OUTPUT_STRATEGY=terminal_tool live
```

Add `-e EVE_TRAN_LIVE_MAX_CASES=1` for a single translation-only check. Diagnostics
report finish reasons, known tool names, and output-token counts, never model
content or tool arguments.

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
and `RERANK_API_KEY`; use credential files or extend the Compose environment for
custom variable names.

Database configuration changes require restart; provider/glossary/rerank changes
can reload. Migrations run at startup under a database advisory lock. Initial
installation requires permission to create the `vector` extension and tables;
production role separation is still a hardening milestone.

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

Readiness requires a configured provider, a reachable database, and—when enabled—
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

## Current limits

The database materializes glossary and optional SDE translation generations and
supports lexical/vector queries. Integration tests use synthetic embeddings.
Production query embedding generation and translation-quality evaluation remain
pending. With SDE disabled, readiness reports `glossary_database` or
`glossary_only`, and translations retain the SDE-unavailable warning.

Do not use `docker compose down -v` as a test-cleanup command: it would also delete
the application's persistent volume. Stop only test services when finished:

```sh
docker compose --profile test stop db-test
```
