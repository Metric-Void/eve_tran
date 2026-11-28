# Implementation milestones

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

## Verification

Compose's race-enabled suite passes against PostgreSQL 17.12 / pgvector 0.8.7;
`go vet ./...` passes. The non-root, read-only app image was checked through
Swagger, liveness, and its container health-check command.

The full public SDE smoke passed for release `20261127T110709Z`: nine tables,
67,863 source records and 40,418 flat translation documents. Official multilingual
Raven/Jita candidates and cache reuse passed. The isolated schema was removed;
no application data or provider credentials were used. CCP's pinned URLs redirect
to content-addressed blobs, so redirects are restricted to the exact manifest
table version on the same origin.

The supplied OpenRouter model advertises tools but not native JSON Schema output.
Native mode is rejected by the free metadata preflight. Of two explicitly
tool-strategy generation attempts, the second (reasoning disabled) passed
structured schema/action checks but failed exact Chinese terminology assertions.
No further generation calls were made and `config.yaml` was not modified during
those live checks. Live target-language passthrough was not reached; its deterministic
tests pass. See `plan.md` for the remaining evaluation work.

## Remaining

Follow [the step-by-step plan](plan.md) for production embedding generation,
full hybrid RAG, evaluations, and deployment hardening.

The running app uses memory exact-match or database lexical terminology retrieval,
including flat official translation documents when SDE is enabled and synchronized.
Production query embeddings are not generated yet. Vector integration tests use
synthetic vectors, not paid embedding calls. Language classification relies on the
configured LLM; no numerical confidence is exposed. Public SDE retrieval is
verified, but no new live translation-quality evaluation was performed.
