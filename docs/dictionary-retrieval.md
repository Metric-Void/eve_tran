# Dictionary-first terminology retrieval

## Default behavior

The translator automatically matches
the entire source message against authorized names/slang before its first model
call. Lookup is entirely local: there is no embedding client, query embedding,
background vector indexer, or hybrid retrieval mode.

When upgrading, remove `embedding`, `retrieval.mode`,
`rerank.candidate_limit`, and `rerank.top_n` from YAML. Configuration is strict:
removed settings fail validation rather than silently doing nothing. Reranking
budgets now come only from the per-mention settings in `retrieval`.
Historical SQL migrations and stored vector caches are retained without writes
or deletion; the runtime no longer uses them. Existing databases need no vector
recalculation.

## Data and algorithm

1. **Separate name keys:** migration 005 materializes `sde_names` and
   `glossary_names`. Each name has a language, normalized lookup key, entry
   identity and provenance. Glossary names also have a scope and name/slang kind.
   Descriptions are not copied into those lookup keys. Existing documents remain
   authoritative projections, and transactional triggers maintain their name
   rows. Existing generations are backfilled without downloads or model calls.
   `database.migration_timeout` defaults to two minutes independently of the
   connection timeout; historical backfills may need longer than a connection.
2. **Exact mention detection:** immutable Aho–Corasick indexes scan every
   position in normalized source text. Longer overlapping names win; multiple
   senses/sources at the same span are preserved. Word boundaries prevent Latin
   substring matches such as `Raven` inside `Ravenous`. CJK does not need generic
   word segmentation. The matching view is NFKC-normalized and lowercased; rune
   offsets refer to `matching_text`, not necessarily the original byte offsets.
3. **Fuzzy unresolved spans:** a character inverted index limits the name
   candidates considered for prefix completion, ordered subsequence omission,
   and bounded Unicode edit-distance matching. The prefix/length and edit
   thresholds are configurable. There are no EVE-specific suffix-removal,
   hardcoded ship names, or SKIN-exclusion rules in this path.
4. **Equivalent-name evidence:** a matched glossary entry may supply additional
   SDE candidates through a shared name in any common language. This is not a
   destructive concept merge; both the glossary and official candidates retain
   their context, source and names. The translation model resolves the sense.
5. **Coverage-first budgeting:** candidates stay grouped by source mention.
   Selection reserves names/provenance for one candidate at each mention first,
   then for additional authored glossary alternatives. Only afterward does it
   share the remaining budget across descriptions and optional public senses.
   `shortened_contexts` reports adaptive description clipping.
   The budget is configured independently of the older 20-entry search
   call. If a mention/candidate limit requires dropping whole groups, positions
   are sampled across the message rather than only taking its beginning.
6. **Optional group reranking:** enable both `rerank.enabled` and
   `retrieval.rerank_ambiguous` to rerank ambiguous groups. At most
   `max_rerank_groups` calls occur per lookup. The existing mean-score cutoff is
   applied within a group, not across unrelated terms in a whole message.
   Each query includes the mention and a local context window controlled by
   `rerank_window_runes` (128 by default), so a homonym is not ranked in isolation.
   This is off by default: the translating LLM normally resolves ambiguities.

The prompt and `search_terms` tool receive `mentions` with matched spans,
candidates, score/method evidence and source-table provenance. Context strings
are capped for prompt size, but full descriptions remain in PostgreSQL.
No automatic substitutions are performed.

## Configuration

See the complete `retrieval` block in `config.example.yaml`. Key controls:

| Setting | Default | Meaning |
| --- | --- | --- |
| `min_runes` | 2 | Minimum public-dictionary exact/fuzzy span; also the glossary fuzzy minimum (explicit full one-character exact queries still work) |
| `min_glossary_runes` | 1 | Minimum exact user-authored glossary span; permits explicit one-character CJK aliases inside messages without lowering public/fuzzy thresholds |
| `max_span_runes` | 48 | Maximum fuzzy span length, not total message length |
| `min_prefix_ratio` | 0.5 | Shortened prefix length / stored name length |
| `min_subsequence_ratio` | 0.65 | Required coverage for ordered-character omissions |
| `min_subsequence_runes` | 3 | Avoid weak two-character subsequence matches |
| `min_edit_similarity` | 0.8 | Minimum normalized edit similarity |
| `min_edit_runes` | 4 | Do not guess substitutions in very short names |
| `max_edits` | 2 | Maximum Unicode insert/delete/substitute operations |
| `candidates_per_mention` | 3 | Ordinary per-mention selection cap; explicit glossary alternatives are retained beyond it, subject to global candidate/payload budgets |
| `max_mentions` / `max_candidates` | 256 / 256 | Context work limits |
| `max_context_runes` | 240 | Description payload per candidate |
| `max_payload_runes` | 48000 | Serialized candidate payload budget |
| `max_fuzzy_candidates` | 128 | Name comparisons retained per fuzzy span |
| `max_fuzzy_comparisons` | 100000 | Total distance/completion comparisons per lookup |

Explicit short glossary names are scanned inside longer messages: for example,
a user entry `针 → filament` can ground the `针` span in `捏针`, with its
transport-related context available to the model before any web research.
Previously the shared two-rune threshold suppressed this entry except for a
whole-query lookup of `针`. The separate glossary threshold fixes that general
retrieval gap; it is not a blind string replacement or a forced sense. A sewing
message may still require a different sense. Public/fuzzy thresholds and Latin
word boundaries remain unchanged. Set `min_glossary_runes: 2` to opt out.

`dictionary_fuzzy_budget_exhausted` and `dictionary_context_truncated` are
reported in traces and translation response warnings, not silently hidden.
Always perform exact scanning first, so fuzzy work exhaustion does not prevent
later exact names from being considered.

Reload YAML with SIGHUP. Public dictionary indexes are shared by immutable SDE
generation; private indexes are scoped and replaced on CSV revision changes.
Failed builds preserve the previous active request snapshot.

## Inspect the database

Adminer exposes the separate name tables directly. For example:

```sql
SELECT language, name, normalized_name
FROM sde_names
WHERE normalized_name = 'typhoon';

SELECT generation, scope, language, kind, name
FROM glossary_names
WHERE normalized_name = '故土';
```

The application uses immutable in-memory name indexes for fast whole-message
scanning. These SQL tables also provide indexed exact-name lookup and a clean
basis for a future SQL fuzzy-search endpoint. No `pg_trgm` extension is required
by this implementation; very short Chinese names need more than trigram matching.

## Findings and limitations

The actual 52,064-entry corpus yielded 3/3 first-example terms, 5/5 order terms,
and 2/5 fleet terms before alias additions. An explicitly supplied alias ablation
recovered 5/5. Subsequently the user added `故故`, `轻拦`, and `海毛鲁斯` to the
real glossary, and all three real API reference translations passed, including
Pochven/Vengeance/Jaguar/Interdictor/Maulus Navy Issue for the fleet sentence.
Each used one model request, without query embeddings or unsolicited commentary.
Semantic slang equivalence cannot be inferred reliably by spelling distance.

Synthetic long-input testing covers 72 known terms rather than a global first
20. These are regression results, not a broad translation-quality benchmark.
Common words can legitimately match EVE names; the LLM must use context.
Short fuzzy names remain ambiguous and can return a few unrelated candidates.
Use a larger real-query evaluation set before tightening thresholds globally.

Reproduce the Python and Go real-corpus checks using
`experiments/retrieval/termbase.py`; raw exports/reports remain in ignored
`.cache/`. The production service has no Python dependency.

## Research informing the design

- [WMT 2025 multi-source retrieval-augmented translation](https://aclanthology.org/2025.wmt-1.20/):
  distinguishes dictionary term matching from sentence-level translation-memory retrieval.
- [Tilde at WMT 2026](https://aclanthology.org/2026.wmt-main.121/):
  compares exact/stemmed/fuzzy terminology recognition and documents scaling limits.
- [TARL at WMT 2026](https://aclanthology.org/2026.wmt-main.119/):
  sentence-level exact/fuzzy n-gram dictionary retrieval, including CJK substring matching.
- [PostgreSQL 17 pg_trgm documentation](https://www.postgresql.org/docs/17/pgtrgm.html):
  useful longer-name fuzzy indexes, with different whole-string and word-similarity semantics.
- Local `evesde_mongo/internal/models/type.go`: a separate reverse-name lookup
  with ordered-subsequence matching, rather than description-vector retrieval.
