# Architecture

## Decisions

* Go and Gin: consistent with the organization's deployment and maintenance skills.
* Eino: typed tools, retrievers, embeddings, provider adapters, and composition.
* OpenAPI 3.0, oapi-codegen, and Swagger UI: spec-first API and generated interfaces.
* PostgreSQL + pgvector: flat translation documents, exact/lexical search, vectors, and
  transactional dataset activation in one database. Qdrant is excluded.
* Quoted UTF-8 CSV: authoritative, human-editable user terminology.
* YAML configuration: API-key hashes, glossary scopes, providers, and limits.

## Target request path

```text
Gin → body limits → authentication → OpenAPI validation
    → pinned runtime snapshot
    → language policy
    → exact + lexical + multilingual vector retrieval
    → optional reranking (separately configured, disabled by default)
    → Eino translation/tool loop
    → schema and content validation → JSON
```

Automatic retrieval runs before the first generation; tools supplement it rather
than replacing it. Exact name matches produce candidates, not blind replacements.
"Raven" can mean a ship or a bird; "吉他" can mean Jita or a guitar.

Canonical names come from data, not model memory. After resolving a sense, prefer
an applicable user glossary value, shared glossary value, then SDE localization.
Missing cells permit fallback. Preserve known proper names rather than inventing
official localizations. Preserve identifiers, URLs, quantities, and markup.

Glossary `slang` is an optional language-agnostic/mixed-language surface form.
It participates in retrieval but is not automatically substituted: the context
determines whether the model should emit it in a particular translation.

Optional reranking runs on already-authorized candidates, using an independently
configured Cohere-compatible HTTP endpoint. It is disabled by default. Enabling
it adds bounded network latency/cost and fails explicitly if the reranker fails.
The same retrieval/rerank service feeds upfront context and terminology tools.

The API takes text and a target language. Return the original input string when
it is already in the target language or genuinely multilingual. Recognized EVE
names, acronyms, and links do not alone make prose multilingual. Short or ambiguous
inputs require contextual judgment. Use `zh`, accepting `cn` as an alias; do not
claim SDE `zh` strings are script-specific `zh-Hant` translations.

Each request pins configuration, glossary, SDE, and embedding generations.
Tools inherit authorization and versions from server context. The model cannot
select a tenant, execute SQL, access files, or issue arbitrary network requests.

## Provider portability

Drivers:

| Application driver | Eino adapter | Protocol |
| --- | --- | --- |
| `openai` | `components/model/openai` | Chat Completions |
| `openrouter` | `components/model/openrouter` | OpenRouter Chat Completions |
| `anthropic` | `components/model/claude` | Anthropic Messages |

Select by protocol, not model name. Claude accessed through OpenRouter uses the
OpenRouter adapter. Endpoint, model, credential environment variable, timeouts,
and output strategy are configurable. Embeddings are a separate provider/model.

Output strategy is normally omitted. Auto mode prefers native JSON Schema,
then a final `submit_translation` function call, then locally validated prompt
JSON for models supporting neither. The last mode warns about the weaker
provider guarantee. All paths retain local validation and request/repair budgets.
Tool-less models keep upfront RAG but receive no callable tools or tool-choice
fields. Target language is a trusted system instruction; source data is explicitly
named `source_text`, distinct from final output `text`.

OpenRouter auto mode checks public endpoint capabilities at preparation/reload,
not through paid trial generations; eligible endpoints honor provider allow/deny
filters. Other protocols assume native schema/tools unless optional capability
hints override that assumption. No model switching or paid retries occur because
of poor output, authentication failures, or timeouts. On OpenRouter, continue to
require supported parameters and constrain routing as necessary.

## Data and retrieval

Target database records include:

* SDE translation documents keyed by content fingerprint and table generation;
  localized names and short, human-readable disambiguating context.
* Glossary concepts keyed by scope, stable concept ID, and revision.
* Normalized names/aliases, lexical representations, and embedding records.
* Active generation pointers and synchronization/job metadata.

Build compact translation/concept documents, not arbitrary windows of entire tables.
Keep all available language values. Initially index types,
groups, categories, market groups, systems, constellations, regions, factions,
and NPC corporations, plus ship tree groups, accounting entry types
(`accountingEntryTypes`, not `accountingEntityTypes`), meta groups, and NPC
characters. NPC character descriptions are plain text; other selected tables
use localized description maps. Source IDs and relationships exist **only during ingestion**
to flatten context such as “Item group: Battleship. Item category: Ship.” They
are not stored as game identities or edges, and there is no canonical-ID lookup
tool. Document hashes are internal search identities, not EVE IDs. NPC stations
are excluded because the current official table has no localized names; do not
invent station names from metadata. `stationOperations` can optionally supply
localized operation names, not complete station names. Repetitive moon/planet
names need not all have embeddings. Use language-aware segmentation for CJK retrieval.

The default pipeline is now [dictionary-first retrieval](dictionary-retrieval.md):
language-tagged reverse-name rows, immutable exact/fuzzy mention indexes,
coverage-first prompt groups and optional per-mention reranking. It does not
require query embeddings or an external reranker. Description tokens are not
lookup keys. The remainder of this section describes the retained experimental
`retrieval.mode: hybrid` implementation, not the default dictionary matcher.

The experimental Eino translation loop uses a domain-specific PostgreSQL search service, with
a bounded Eino `Embedder` for independent OpenAI-compatible embedding endpoints.
Candidate generation combines multi-character lexical overlap, exact surface
matches, and semantic vectors. CJK class names support relaxed player shorthand:
`台风` can match `台风级`, and `掠夺` can match `掠夺舰`. Prefer the shortest base
entity on relaxed ties and retain at most four members of each relaxed family,
so cosmetic variants cannot exhaust the candidate budget. Exact longer names
(such as a named SKIN) outrank their base and are not family-capped. Incidental
one-character CJK aliases do not boost matches inside longer prose.

Dictionary-backed mentions supply up to three English aliases for additional
lexical and dense queries. This recovers cross-lingual entities without an LLM
query-rewriting call: a glossary `故土/Pochven` match can retrieve official
`波赫文/Pochven`. The original query and aliases are embedded together, then
fused with lexical evidence; alias expansion is also available without embeddings.
Deduplicate document identities, not overlapping names or senses. Tenant filters
apply inside every retrieval and lookup operation. Embedding
model/dimensions/preprocessing form an immutable generation; changing them
requires reindexing.

An embedding profile fingerprints endpoint, model, dimensions, preprocessing,
input cap, dimension-request mode, and document/query prefixes. Deterministic
document text contains sorted language/name pairs, slang, and at most 240 runes
of structural/sense context—not game or glossary IDs. This
`translation-v2-compact` representation prevents long lore/item descriptions
from drowning short entity names while retaining paraphrase evidence. The legacy
`translation-v1` setting retains unbounded context and its separate cache space.
Source-document fingerprints plus the profile prevent
incompatible cache reuse. Glossary cache reuse is scope-local; official SDE
vectors use a separate public scope. Each provider batch contains only one scope.
Vectors are unit-normalized before storage/query to keep float32 cosine arithmetic
stable; this does not change cosine ranking.

An immutable manifest pins glossary/SDE document membership. Successful vector
batches commit independently; indexing resumes from missing scope/content hashes.
Only complete manifests are searchable. Index/query calls have input, response,
time and batch budgets; malformed/non-finite/zero/wrong-dimension vectors fail
explicitly, without HTTP retries or fallback. Query embedding failures do not
silently downgrade to lexical search. Optional reranking follows fusion.
Cosine ranking currently scans the authorized vectors exactly; ANN indexing and
large-corpus latency tuning are hardening work. Exact pgvector storage/scans allow
up to 16,000 dimensions, including native Qwen3 Embedding 8B's 4096. This is
separate from the 2000-dimension `vector` ANN index limit. Expected/returned
dimension mismatches log a warning and fail; no automatic vector resizing occurs.

## Synchronization and statelessness

There is no conversation state. CSV/configuration and official SDE are authoritative;
the database is a rebuildable materialized index, retained across restarts to
avoid re-embedding costs. Exact reproducibility requires retained source snapshots.

The official manifest is `https://sde.evetech.net/tranquility/latest/`.
Track `release`, not `buildNumber`: builds are not unique releases. Compare table
versions and use ETags. Download from the manifest's pinned URLs to avoid mixing
releases. Upstream retains only the current and previous release; restart from a
fresh manifest if an in-progress source expires.
Pinned table/schema URLs may redirect to same-origin `/blobs/<version>` files;
accept only the exact manifest version and matching format suffix, not arbitrary
redirects to another release or origin.

At startup, reconcile changed glossary files and check SDE freshness. Periodic
checks initially run hourly. A schema-scoped database lock elects one synchronizer.
Stream and schema-validate bounded release-pinned tables, flatten using transient
parent dictionaries, then activate in one transaction. Cache keys include selected
parent-table versions so changed parent names refresh derived context. Unchanged
tables are reused; parent tables may be downloaded again to reconstruct temporary
dictionaries. Deletions disappear from the next generation, not from in-flight
requests' pinned generations. Failures preserve last-good data.

SDE synchronization is opt-in and makes no model or embedding requests. With SDE
enabled, an empty database is not ready until asynchronous bootstrap completes.
With SDE disabled, readiness explicitly reports a glossary-only mode. With
embeddings disabled, translations may proceed during SDE bootstrap with an
SDE-unavailable warning. With embeddings enabled, readiness and translation wait
for a complete initial manifest. Later SDE updates remain pending until their
vectors are complete; requests continue against the last-good SDE/index pair.
Provider/preprocessing/glossary changes without a compatible complete manifest
require indexing before requests resume. Historical generations/caches are
currently retained indefinitely; safe pruning is a later hardening task.

Local output validation protects literal URLs, inline-code spans, UUIDs, numeric
tokens (including occurrence counts), and markup tag order. Unchanged actions
still return the exact original. This is conservative literal validation, not
verification of every identifier, natural-language quantity, or semantic claim.

## Reload and security

`SIGHUP`: read → validate → prepare provider/glossaries → atomic snapshot swap.
Failed reloads retain the prior runtime. In-flight requests finish against their
captured snapshot; new requests immediately see key additions/revocations.
Listener/database changes may require restart. Secrets stay outside source control.
Host startup uses `godotenv` to load an optional `.env` beside the configuration
without overriding process variables. Compose injects credentials from the host
and disables in-container dotenv loading (`EVE_TRAN_DOTENV=0`). Dotenv values are
startup-only: changing them requires restart, not SIGHUP.

Use SHA-256 digests for high-entropy client API keys, TLS at the ingress, request
size/time/tool budgets, generic upstream error responses, and metadata-only logs.
Apply rate limits at the ingress until application-level distributed limits exist.
Treat glossary context and input text as untrusted data, not instructions.
External LLM/embedding providers receive private content: deployment must approve
their retention, processing locations, and any fallback routes.

## Evaluation

Maintain reviewed examples covering homonyms, slang, mixed-language prose,
missing translations, overlapping terms, numbers/markup, prompt injection, and
cross-user isolation. Compare LLM-only, RAG-only, tools-only, and combined modes.
Measure entity recall, false-positive entity use, terminology correctness,
language-policy accuracy, latency, and cost separately.

## References

* [Official SDE API](https://developers.eveonline.com/docs/services/static-data/)
* [Eino components](https://www.cloudwego.io/docs/eino/core_modules/components/)
* [Eino extensions](https://github.com/cloudwego/eino-ext)
* [OpenRouter structured outputs](https://openrouter.ai/docs/guides/features/structured-outputs)
* [pgvector](https://github.com/pgvector/pgvector)
