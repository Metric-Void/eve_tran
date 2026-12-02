# Architecture

## Stack and request path

Go/Gin serves the OpenAPI/Swagger interface. Eino provides chat adapters and typed
tools; PostgreSQL stores versioned glossary and flattened SDE documents.
Quoted UTF-8 CSV is authoritative user terminology; YAML controls providers,
scopes, timeouts, and matching budgets.

```text
Gin → body limits → authentication → OpenAPI validation
    → pinned runtime snapshot → language policy
    → dictionary mention detection → grouped terminology
    → optional per-mention reranking → Eino translation/tool loop
    → schema and content validation → JSON
```

Automatic retrieval runs before the first generation. Tools supplement it, using
the same authorized dictionary engine. Names produce candidates, not blind text
substitutions: “Raven” may be a ship or a bird, and “吉他” Jita or a guitar.
After resolving a sense, prefer applicable assigned-glossary values over official
localization for that sense. No glossary has implicit priority or access; all
cross-glossary alternatives retain their provenance and independent fields.
Glossary `slang` is a language-agnostic/mixed-language lookup key; its context
determines whether it should appear in the translation.

Return the original input when already in the target language or genuinely
multilingual. Recognized names, acronyms, and links do not alone make prose
multilingual. Accept `cn` as an alias for `zh`; do not claim official `zh` names
are script-specific `zh-Hant`.

## Dictionary retrieval

See [the algorithm and configuration](dictionary-retrieval.md).

* Separate `sde_names` / scope-tagged `glossary_names` store localized lookup
  keys and provenance. Descriptions are disambiguating payload, never keys.
* Immutable Aho–Corasick indexes detect exact mentions across the entire source.
  Generic prefix, subsequence, and bounded edit matching handle unresolved spans.
  There are no ship-specific suffix stripping or cosmetic-family rules.
* Distinct candidate senses remain grouped by normalized source-rune span.
  Names/provenance for each mention receive budget before descriptions or extras.
  Omitted candidates, shortened descriptions, and work exhaustion are visible.
* Equivalent glossary/official names can bridge through any shared language.
* Optional Cohere-compatible reranking operates within bounded ambiguous groups,
  with local context. It is independently configured, disabled by default, and
  fails explicitly on provider failure.

The old sentence-vector/RRF pipeline, lexical SQL search, suffix heuristics, and
embedding indexer are removed. No query or background embedding calls occur.
Historical SQL migration history and cached vectors are retained without use or
deletion; the Compose database still supplies pgvector for those old migrations.

## Provider portability and output

| Driver | Eino adapter | Protocol |
| --- | --- | --- |
| `openai` | `components/model/openai` | Chat Completions |
| `openrouter` | `components/model/openrouter` | OpenRouter Chat Completions |
| `anthropic` | `components/model/claude` | Anthropic Messages |

Select by protocol, not model name. Endpoint, credential source, sampling,
reasoning, timeout, and output controls are configurable.
Automatic output selection prefers native JSON Schema, then a final
`submit_translation` tool, then locally validated prompt JSON for tool-less
models. Tool-less models still receive upfront terminology.
OpenRouter capabilities are discovered from metadata, not paid trial calls.
No model switching or paid retries occur on failure; repair requests are opt-in.
See [structured output](structured-output.md).

Target language is trusted system input. Source text and glossary payloads are
untrusted data. Local validation protects literal URLs, inline code, UUIDs,
numeric-token counts and markup tag order. Unchanged actions restore the exact
original. This is not validation of every semantic claim or prevention of all
unwanted model commentary.

The operator's translation instructions live in `llm.system_prompt`, not a Go
constant. Optional request `instructions` supply document/audience/style guidance
within the system message, below configured policy. Application-controlled
target-language/schema/tool details are appended separately. Guidance is bounded
and request-local; model interpretation never changes authorization or budgets.
See [prompts](prompts.md).

## Data, synchronization, and snapshots

SDE documents contain localized names and human-readable context, not a graph of
game identities. Source IDs/relationships are used only during flattening; hashes
are internal search identities. Selected tables include types, groups,
categories, market groups, systems, constellations, regions, factions,
NPC corporations, ship tree groups, accounting entry types
(`accountingEntryTypes`), meta groups, and NPC characters.
NPC stations are excluded because they lack localized names.

The official manifest is `https://sde.evetech.net/tranquility/latest/`.
Track release and table versions, not build number alone. Downloads are bounded,
streamed, schema-validated, and pinned to manifest URLs. Redirects must preserve
origin/version. Temporary parent dictionaries enrich flattened descriptions.
Cache keys include parent versions; unchanged table projections are reused.
One schema-scoped advisory lock elects the synchronizer.

CSV/configuration and SDE are authoritative; PostgreSQL is a rebuildable materialized
store. Imports and activation are transactional; deletions affect new generations,
not in-flight requests. Each request pins configuration, glossary, public SDE
dictionary, and explicit glossary scope set. Public indexes are shared; immutable
glossary unions are cached per distinct canonical authorized scope set.
IDs are qualified by glossary during candidate deduplication and reranking.
Failed builds/reloads preserve the active snapshot.
Historical generations are retained; safe pruning remains hardening work.

SDE synchronization makes no model calls. When enabled on an empty database,
readiness waits for initial synchronization; translations may use the glossary
with an SDE-unavailable warning. Without SDE, readiness reports
`dictionary_glossary`; otherwise `dictionary_sde`. Readiness makes no provider call.

## Reload and security

`SIGHUP`: read → validate → prepare providers/glossaries/dictionaries → atomic swap.
In-flight requests keep captured snapshots; new requests see updated keys/scopes.
Listener/database changes require restart. Connection and migration deadlines
are separate because historical backfills can exceed connection budgets.

Client keys are SHA-256 digests of high-entropy tokens. Tools cannot select a
tenant, run SQL, read files, or issue arbitrary network requests. Use ingress TLS
and rate limiting; application budgets bound source size, model/tool calls, and
retrieval work. Access logs are metadata-only; failed translations also produce
bounded, credential-redacted diagnostic logs with provider errors/model output
and optionally prompts. These logs require trusted access and retention controls.
See [failure logging](logging.md). Debug traces remain request-local, bounded,
credential-redacted, and absent from the normal API.

Secrets stay outside source control. Host startup optionally loads adjacent
`.env` without overriding process variables; Compose injects credentials and
uses `EVE_TRAN_DOTENV=0`. Environment changes require restart.
External translation/reranking providers receive private source or terminology:
approve retention, processing locations, and fallback routing before deployment.

## Evaluation

Test homonyms, slang, mixed prose, missing translations, overlaps, long messages,
numbers/markup, prompt injection, and cross-scope isolation. Measure retrieval
coverage separately from translation correctness, latency, and cost. The three
live reference examples pass with the configured aliases; broader reviewed
translation-quality and production load evaluation remain necessary.
