# Step-by-step implementation plan

This records the original implementation milestones, including approaches later
superseded. The embedding/hybrid and lexical retrieval runtime has been removed.
See [dictionary retrieval plan](dictionary-retrieval-plan.md) for the completed
replacement and [architecture](architecture.md) for current behavior.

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

- [x] Avoid printing credentials/provider bodies; change real settings only with
  user authorization (initial checks left configuration unchanged).
- [x] Add an opt-in live test using the configured model and output strategy.
- [x] Cap live checks at two short translations, 512 output tokens per generation,
  zero lookup rounds, capability-based strategy selection before generation,
  no automatic model fallback, and no network retries.
- [x] Check one translated message and one exact original-string passthrough
  (passed with the replacement Qwen3.8 Flash, not the earlier Nemotron).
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

User-authorized follow-up on 2026-11-28: the newly configured Nemotron Ultra
model's output strategy was corrected to `terminal_tool`. One generation passed
schema/action checks but failed Chinese terminology assertions; a separately
selected target-language case passed exact original-string preservation. Step 4's
combined translation-quality gate remains open.

The next configured model, `qwen/qwen3.8-flash`, passed both cases using native
JSON Schema. Observed translation: `把乌鸦级移到吉他。`; passthrough preserved the exact
input. The earlier Nemotron text was not retained, only its failed terminology
assertion. Future public-fixture checks can explicitly print observed text.
Broader reviewed quality evaluation remains in step 7.

After the user restored Nemotron 3.5 Lightning, auto selection chose final-tool
output from public capabilities. Captured failure: it returned the English source
unchanged while declaring `translated`. Making the target language a trusted
system instruction and naming source data `source_text` produced
`把乌鸦级运到吉他。` in one subsequent bounded check. Strategy selection is now
optional/automatic and tool-less models retain upfront RAG with strict local JSON
validation. The separate exact-input passthrough case passed as well. Broad model
evaluation remains pending.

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

- [x] Configure embeddings independently from chat/rerank.
- [x] Track model, dimensions, preprocessing version, and content fingerprints.
- [x] Batch and resume indexing; reuse unchanged embeddings.
- [x] Generate query embeddings and fuse exact, lexical, and semantic candidates.
- [x] Expand translation-document lookup and protected-content validation, without
  introducing canonical game-ID tools or a persisted entity graph.
- [x] Evaluate candidate recall for homonyms, slang, CJK, and sparse translations
  using deterministic fixtures. Actual translation-quality evaluation remains in step 7.

Done when production requests use actual embedding retrieval, not merely a vector
column or synthetic test vectors.

Embeddings are disabled by default. When enabled, the production path makes
bounded OpenAI-compatible HTTP document/query embedding requests via an Eino
Embedder, then searches PostgreSQL cosine vectors. Compose tests exercise this
complete path with deterministic local HTTP vectors, not a paid provider. No
third-party embedding compatibility or live translation-quality claim is made.

Subsequent user-authorized Qwen/OpenRouter smoke verified 1536-dimensional output
and three public semantic matches in one six-input request: 173 input tokens,
reported cost $0.00000173. The earlier 10-second attempt timed out; its usage is
unknown. Only small probes ran, not full-corpus indexing or a retrieval-quality
benchmark. Settings and exact corrections are recorded in `implementation.md`.
At the user's request, configuration then changed to native 4096 output without
requesting reduction, verified live with the same three semantic matches and
reported cost. Migration/tests cover native 4096 storage and cosine ranking;
returned-size mismatches log a warning and fail.

## 7. Harden and package

- [x] Add an opt-in local debug workbench, isolated DB bootstrap, bounded private
  request traces and provider-aware reasoning configuration (no live calls needed).
- [ ] Complete a reviewed translation/evaluation corpus.
- [ ] Validate key rotation and generation pinning during concurrent requests.
- [ ] Add synchronization metrics, cost/token visibility, ingress rate limiting,
  offline Swagger assets, backup/rebuild guidance, and deployment instructions.
- [ ] Add safe historical-generation pruning while preserving in-flight requests.
- [ ] Run full Compose integration tests and a small approved live-provider smoke.

Never run `docker compose down -v` against user data as part of automated tests.
