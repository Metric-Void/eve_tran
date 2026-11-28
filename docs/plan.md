# Step-by-step implementation plan

This is the working plan, in dependency order. Status is updated as work lands.
The architecture in `architecture.md` remains the target, not a claim that every
component is already implemented.

## 1. Establish reproducible Compose infrastructure

- [x] Add a multi-stage Go image and a Compose package with PostgreSQL/pgvector.
- [x] Separate normal application startup, deterministic integration tests, and
  explicit opt-in live-provider tests through Compose profiles.
- [x] Use health checks, isolated test databases, named database storage, and
  read-only configuration mounts. Never bake `config.yaml` or secrets into images.
- [x] Run database tests against Compose PostgreSQL, not SQLite or a mock.

Done when Compose can build the app/test image, start a healthy pgvector database,
and run the deterministic suite without credentials or provider calls.

## 2. Add the database-backed retrieval foundation

- [x] Add validated database configuration and PostgreSQL connection lifecycle.
- [x] Embed and apply transactional, versioned migrations under an advisory lock.
- [x] Import fully validated CSV snapshots transactionally and idempotently.
- [x] Preserve optional language-agnostic `slang` in imports, search, and model
  context; context governs whether slang is emitted.
- [x] Pin glossary generation and user scope on every search.
- [x] Add exact/lexical candidate retrieval and pgvector similarity queries.
- [x] Test deletion/revision isolation, shared-to-user fallback, tenant isolation,
  vector dimensions/model isolation, and transactional behavior.

Done when the API can use the database for glossary candidate retrieval and real
pgvector queries pass using synthetic embeddings. This does not yet imply that
production embedding generation or full SDE RAG is ready.

## 3. Add optional reranking

- [x] Add an independent, disabled-by-default rerank configuration.
- [x] Implement a bounded Cohere-compatible HTTP rerank adapter; credentials and
  endpoint are separate from chat and embedding providers.
- [x] Apply reranking after scoped retrieval, before prompt injection and tool results.
- [x] Validate returned indices/scores, bound response size and timeout, and fail
  explicitly rather than silently ignoring a configured reranker failure.
- [x] Test disabled mode (zero rerank calls), reordering, malformed responses,
  timeouts, and scope preservation without paid requests.

Done when enabling rerank changes candidate ordering for both automatic retrieval
and lookup tools, while disabling it makes no additional external calls.

## 4. Verify the configured OpenRouter endpoint economically

- [x] Keep `config.yaml` unchanged and avoid printing credentials or provider bodies.
- [x] Add an opt-in live test using the configured model and output strategy.
- [x] Cap live checks at two short translations, 512 output tokens per generation,
  zero lookup rounds, no automatic strategy/model fallback, and no automatic retries.
- [ ] Check one translated message and one exact original-string passthrough.
- [x] Document/test tool-based structured output for models without native JSON
  Schema. Keep optional validation repairs bounded and disabled during live smoke.
- [x] Report incompatible model capabilities or depleted/rate-limited credits
  without repeatedly trying other models.

The live harness may adapt a token accidentally placed in `api_key_env` **in
memory only**. Normal application configuration still requires an environment
variable name or a credential file. Live tests never run in the default suite.

Verification on 2026-11-27: Compose race-enabled tests and `go vet` pass. PostgreSQL
17.12 / pgvector 0.8.7 is exercised directly. The non-root read-only app image serves
Swagger and health endpoints against the Compose test database.

OpenRouter's public metadata rejects native JSON Schema for the configured model
before any generation. Two subsequent, explicitly tool-strategy generation
attempts were made total: the first failed structured-result validation; after
disabling reasoning for the small token budget, the second passed schema/action
validation but failed exact Chinese EVE terminology assertions. Live calls stopped
at that limit. The already-target-language case was not reached live. This is not
a passing translation-quality evaluation; no alternative model was tried.

## 5. Implement official SDE synchronization

- [x] Fetch the official manifest with ETags and track `release` plus table versions.
- [x] Stream selected tables from release-pinned URLs; validate supported schemas.
- [x] Flatten localized names and disambiguating context; do not persist EVE IDs
  or relationships. Exclude station metadata without localized names.
- [x] Stage updates and deletions; activate only complete validated generations.
- [x] Elect a single synchronizer; retain last-good data after update failures.
- [x] Test using minimal HTTP fixtures and Compose PostgreSQL before a real download.
- [x] Verify a complete real public SDE import (no model/embedding requests).

Done when upfront retrieval and `search_terms` use consistent flat SDE translation
generations, and readiness reflects initial SDE bootstrap when enabled.

Public smoke passed for release `20261127T110709Z`: nine tables, 67,863 source
records, 40,418 deduplicated/published translation documents. Official multilingual
Raven/Jita candidates and cache reuse were verified in an isolated test schema,
which was removed afterward. No model/embedding requests were made.

## 6. Add production embedding generation and hybrid RAG

- [ ] Configure embeddings independently from chat/rerank.
- [ ] Track model, dimensions, preprocessing version, and content fingerprints.
- [ ] Batch and resume indexing; reuse unchanged embeddings.
- [ ] Generate query embeddings and fuse exact, lexical, and semantic candidates.
- [ ] Expand translation-document lookup and protected-content validation, without
  introducing canonical game-ID tools or a persisted entity graph.
- [ ] Evaluate homonyms, slang, CJK tokenization, and missing translations.

Done when production requests use actual embedding retrieval, not merely a vector
column or synthetic test vectors.

## 7. Harden and package

- [ ] Complete a reviewed translation/evaluation corpus.
- [ ] Validate key rotation and generation pinning during concurrent requests.
- [ ] Add synchronization metrics, cost/token visibility, ingress rate limiting,
  offline Swagger assets, backup/rebuild guidance, and deployment instructions.
- [ ] Add safe historical-generation pruning while preserving in-flight requests.
- [ ] Run full Compose integration tests and a small approved live-provider smoke.

Never run `docker compose down -v` against user data as part of automated tests.
