# Dictionary-first retrieval: execution plan

**Current status:** P0–P5 are complete. After the user saved the real glossary
aliases, retrieval covered 3/3, 5/5, and 5/5 reference targets; all three live
translations passed. The superseded embedding/hybrid/SQL-token runtime and
its configuration have now been removed. The chronology below records earlier
intermediate states, not current configuration instructions.

## Goal and boundaries

Find all relevant terminology mentions in chats and short paragraphs, attach
authorized multilingual dictionary candidates, and leave contextual sense
selection to the translator. Names/aliases are lookup keys; descriptions are
disambiguating payload, not competing keys. Production remains Go/PostgreSQL.

Preserve unrelated workspace changes, including sampling controls. Use local
checkpoint commits; do not push. Do not clear databases or vector caches.
Prototype results must distinguish algorithmic recovery from aliases supplied
explicitly for an experiment. No EVE-specific suffix or ship-name rules.

## Milestones

- [x] P0: record this plan and checkpoint the existing workspace.
- [x] P1: run reproducible Python/uv comparisons on the actual SDE/glossary.
  Compare exact span matching, prefix/subsequence completion, edit distance,
  sentence vectors and known-mention vectors. Include all three examples,
  a long paragraph containing at least 72 terms, typos, exact cosmetics,
  mixed-language terms, and ordinary-language homonyms.
- [x] P2: introduce structured name/alias rows and a reusable, immutable
  dictionary index. Preserve language, scope, source table and entry identity.
  Backfill existing generations without re-downloading SDE or re-embedding.
- [x] P3: implement exact whole-input scanning, bounded fuzzy span search,
  per-mention candidate groups, and coverage-first context budgets. Put
  thresholds/work limits in YAML. Record match evidence and truncation.
- [x] P4: integrate dictionary retrieval into the actual translator and lookup
  tools. Make embeddings optional rather than a prerequisite for dictionary
  readiness. Avoid global rerank means across unrelated mentions; optional
  reranking applies to ambiguous mention groups only.
- [x] P5: run regression/security/SQL/race tests, real-corpus retrieval checks
  and bounded translation smoke tests where useful. Update configuration/docs
  and checkpoint the working result.
- [x] P6: verify user-supplied real aliases; remove superseded runtime code,
  configuration, obsolete probes and dependencies; retain migration history and
  stored caches without destructive database changes.

## Proposed algorithm

1. Build a reverse index over separate normalized localized names and explicit
   aliases. Use Unicode normalization, retain language and provenance, and never
   collapse distinct entries merely because their names overlap.
2. Scan the whole source with an exact trie/multi-pattern matcher. Record spans,
   prefer longer overlapping matches, preserve multiple senses for each span.
   Latin boundaries prevent `Ravenous` matching `Raven`; CJK does not require
   whitespace segmentation.
3. Search unresolved bounded spans using a name-only character inverted index.
   Rank exact, prefix/subsequence, and bounded edit-distance evidence. Penalize
   gratuitously long completions generically, not with a SKIN exclusion list.
   Explicit aliases resolve genuinely non-orthographic slang.
4. Expand a matched glossary name to equivalent official name rows only as
   additional candidates, not as a destructive entity merge. Keep provenance.
5. Assemble context round-robin across mentions before adding extra senses.
   Apply configurable entry/character/work budgets with visible diagnostics.
6. Translation receives source spans, candidate translations and short context.
   Tools reuse this lookup. Optional semantic search remains a separate
   explicitly configured fallback, evaluated against the dictionary baseline.

## Acceptance criteria

- Base ship/group candidates recovered without cosmetic candidates excluding
  them; explicitly named cosmetics remain retrievable.
- Every known mention in a long input is considered; no hidden first-three
  query cap or global first-20 truncation. Exhausted budgets are reported.
- Missing aliases are reported honestly. An alias ablation is not counted as
  inference from SDE.
- Context-only word overlap cannot be mistaken for a dictionary-name match.
- Private names, aliases and context never enter another caller's results.
- YAML reloads atomically replace compatible dictionary snapshots and reflect
  updates/deletions. Failed builds retain last-good snapshots.
- Deterministic tests and Compose race tests pass; experiments and limitations
  are documented. Do not claim broad translation quality from three examples.

## Progress log

### P0

Recorded the agreed dictionary-first design. Existing embedding/heuristic
experiments and pre-existing sampling changes are preserved in the baseline
checkpoint. Python bytecode/cache files are excluded.

### P1

Read-only prototypes over 52,064 current entries (104,051 Chinese/English name
rows including glossary slang): dictionary exact+generic prefix/edit matching
recovers 3/3 first-example targets and 5/5 order targets. The fleet example
recovers 2/5 before adding explicit aliases. Aho–Corasick exact matching covers
72/72 official names in a synthetic long paragraph; a flat 20-candidate budget
covers only 20/72. Targeted timings: roughly 3–4 ms for the first two examples,
64 ms for the fleet example, 2 ms for long exact matching, and 461 ms to build
the Python index. These are local measurements, not a general benchmark.

For comparison, current full-sentence compact-vector retrieval covered 2/3, 3/5
and 0/5 targets at 40 results. Initial pure edit matching at short CJK lengths
created incorrect spans such as `台风进`; revised prototype uses generic prefix
completion for short names and reserves edit substitutions for longer spans.
No new aliases were written to the real glossary. Reproducers and test cases
are in `experiments/retrieval/termbase.py` and `termbase_cases.json`; private
raw reports remain in ignored `.cache/`.

### P2

Added migration `005_dictionary_names.sql`: language-tagged `sde_names` and
scope-tagged `glossary_names` have independent normalized lookup keys, foreign
keys and indexes. Transactional insert triggers maintain the projections, and
the migration backfills existing generations without provider calls.
Public dictionary documents retain source-table provenance; private indexes
are kept separate. Added an immutable Go Aho–Corasick name index and generic
prefix/edit matching with explicit budgets. Unit/race tests and Compose SQL
projection/generation tests pass. Runtime integration is in progress; legacy
readiness tests still need explicit hybrid-mode setup.

### P3–P4

Dictionary mode is the default with configurable prefix, ordered-subsequence
and Unicode edit thresholds. All source positions are exact-scanned first.
Results preserve spans, candidate scores/methods, normalized matching text,
source tables and alternative senses. Candidate/context budgets are applied
across mentions before adding extra senses; work/payload exhaustion is visible.
Equivalent-name expansion works through any shared language, not just English.

The translator and lookup tool now accept the grouped dictionary payload, and
the actual first-model-call test verifies 72 mentions rather than a global 20.
Truncation warnings propagate to the API. Reranking is opt-in within ambiguous
groups; the global cross-mention cutoff is bypassed. Dictionary readiness does
not depend on embedding bootstrap; the legacy hybrid test path remains explicit.

The full Compose race suite and `go vet` passed during integration. A real-corpus
Go check retained 3/3, 5/5 and 2/5 unaugmented example coverage at approximately
1/4/32 ms. Compact frozen trie transitions reduced the measured post-GC test
heap from roughly 670 MiB to 293 MiB (52,064 entries, all localized names);
index build takes around two seconds locally. This is not a production load test.
The schema backfill, live debug startup and bounded end-to-end checks remain P5.

### P5

Full isolated Compose race tests, `go vet`, grouped-prompt tests, scope isolation,
SDE snapshot reload/pinning and dictionary readiness during blocked embedding
bootstrap pass. The runtime image builds. The real debug migration backfilled
738,642 historical SDE name rows and 25 glossary name/slang rows.

The real backfill exposed a startup timeout: migrations shared the ten-second
connection deadline. Added independent, validated `database.migration_timeout`
(default two minutes) and a debug healthcheck startup grace period. The real
service is now healthy with this migration applied. Existing vector caches and
CSV files were left intact.

Four bounded configured-model calls were made: the first two real API examples
translated correctly with zero query-embedding calls. The unaugmented fleet
example failed (including unwanted meta-commentary inside otherwise valid
structured output). One explicitly aliased, isolated fixture then produced the
intended Pochven/Vengeance/Jaguar/Interdictor/Maulus Navy Issue translation.
The aliases were not added to real CSVs and this is not counted as inference.
The opt-in smoke scripts/tests preserve reproducibility without automatic paid
requests in the normal suite.

A 72-name paragraph drawn from the actual multilingual corpus exposed context
budget crowding: full descriptions initially retained 68/72 mentions. Changed
allocation to reserve minimal names/provenance for every mention before
distributing description space and extra senses. It now covers 72/72 under the
default 48,000-rune candidate budget, with visible warnings if additional senses
are omitted; with a larger budget no truncation occurs. Post-GC corpus-evaluator
heap is about 300 MiB, and default example lookups remain about 1/4/31 ms locally.

Debug is deployed in dictionary mode; Adminer/database stay running. Only the
isolated test database is stopped after verification. Checkpoints remain local.

### P6: real glossary validation and retirement of the old pipeline

The saved CSV initially had two `dictor` IDs; renamed the English alias row to
`dictor_en_alias` without changing its names, slang, or policy. Reload then
activated all aliases. The three live debug API translations passed, including
the Pochven/Vengeance/Jaguar/Interdictor/Maulus Navy Issue fleet. Each used one
model request and zero query-embedding calls; no commentary leaked in these
responses. These are narrow observed results, not a general guarantee.

The updated 52,068-entry corpus recovers 3/3, 5/5, and 5/5 targets at approximately
1/4/8 ms. Its 72-name paragraph still covers 72/72 at the default payload budget
(additional senses can be visibly omitted); post-GC evaluator heap is ~301 MiB.
The Python export now reads active SDE/imported glossary generations directly,
not an old vector manifest, and makes no embedding calls.

Removed runtime embedding clients/indexing/readiness, vector/RRF/SQL lexical
queries, English-only query anchors, class-suffix/cosmetic-family heuristics,
old vector-only tests/probes, and the pgvector Go dependency. The translator's
standalone fallback also builds a dictionary, rather than retaining the old
in-memory heuristic matcher. Optional contextual per-mention reranking remains.
YAML no longer accepts `embedding`, `retrieval.mode`, `rerank.candidate_limit`,
or `rerank.top_n`; updated the local ignored config, example, Compose environment,
API descriptions, debug UI and current documentation. Added explicit rejection
tests and a pinned-alias reload regression.

Historical SQL migrations, legacy columns and stored vectors remain intact; no
DROP, cache reset, vector recalculation, or private-config commit is involved.
Old implementation logs are marked historical; Git preserves removed experiments.

Final verification after retirement: the full Compose race-enabled SQL suite,
`go vet ./...`, and `git diff --check` pass. The rebuilt debug service is healthy.
A further three real API calls against that cleaned runtime again translated all
reference cases correctly (one model call each, no query embeddings, no warnings).
The persistent debug database/Adminer remain running; only `db-test` is stopped.

### ID-free glossary authoring

At the user's request, `id` is now optional in CSV (including blank cells in
legacy files). Deterministic opaque internal identities hash parsed row content,
not position, retaining distinct aliases/senses and stable identities on reorder.
Explicit legacy IDs originally supported partial cross-scope overrides.
That historical behavior is superseded by the current explicit, non-overriding
scope-set design; see [glossary assignments](glossaries.md#explicit-glossary-assignments).
Removed the ID column from the actual example glossary without changing its
names, slang, policies or contexts. Added parser/order/alias/duplicate tests,
ID-free atomic reload coverage, and real SQL import/name-projection checks.
The full Compose race suite and `go vet` pass. The rebuilt debug runtime imported
the ID-free real CSV successfully, and a single further fleet translation
retained all five intended terms with no warnings or extra commentary.
