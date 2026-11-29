# Retrieval experiments

These are **development-only probes**, not production dependencies. They read the
isolated debug database and call only the configured local Ollama embeddings API.
They do not call chat/rerank providers or write to the database.

The newer dictionary-first investigation is documented in
[`docs/dictionary-retrieval.md`](../../docs/dictionary-retrieval.md).
`termbase.py` compares exact/fuzzy terminology recognition and can export an
ignored corpus for the opt-in Go evaluator:

```sh
UV_CACHE_DIR="$PWD/.cache/uv" uv run experiments/retrieval/termbase.py \
  --export-corpus .cache/termbase-corpus.json
EVE_TRAN_DICTIONARY_CORPUS="$PWD/.cache/termbase-corpus.json" \
  go test -count=1 -run TestRealCorpusEvaluation -v ./internal/termbase
```

`--alias-ablation` explicitly supplies three aliases from the reference examples;
those are not inferred from SDE and are never written to real glossaries.
`--dense` invokes only the configured local embedding endpoint for comparison.

**Exception:** `smoke.py` is an explicitly requested, bounded live translation
check through the debug API. It can invoke the configured chat provider and its
lookup tools, and writes private redacted traces only to ignored `.cache/`.
Set `EVE_TRAN_CLIENT_KEY` and pass `--max-cases 1` (default) through `3` deliberately.

From the repository root:

```sh
UV_CACHE_DIR="$PWD/.cache/uv" uv run experiments/retrieval/probe.py
UV_CACHE_DIR="$PWD/.cache/uv" PYTHONUNBUFFERED=1 \
  uv run experiments/retrieval/representations.py
```

`probe.py` compares character n-gram BM25, character unigram+bigram BM25,
Jieba+BM25, full-query dense retrieval, entity-anchor dense retrieval, and naive
RRF against the real corpus. `representations.py` compares current long-context,
240-rune compact-context, and name-only embeddings on Typhoon SKIN hard negatives,
all SDE regions, and Marauder-related records.

Initial release `20261127T110709Z` observations for
`开着台风进故土 762掠夺不及吾`:

* Existing SQL tied the base Typhoon with over 70 longer Typhoon records and cut
  it off by document-hash order. One-character aliases and token overlaps added
  unrelated entries.
* All three name-only BM25 variants recovered the Pochven glossary, Marauder
  group, and base Typhoon in their top 10. Jieba did not beat character n-grams.
* Anchor `台风` put the base Typhoon third in dense retrieval; `掠夺` put the
  Marauder group first. Full-query dense retrieval put them ninth and first.
* Even a dense `Pochven` query did not return the official region in the top 40
  with long-document embeddings. Cross-lingual lexical alias expansion is needed.
* Naive equal-weight RRF over all full/anchor result lists introduced more noise;
  production keeps surface/entity evidence dominant instead.
* Among hard negatives, name-only embeddings ranked Typhoon and Pochven first.
  Compact names + 240 context runes also ranked both first, while preserving some
  description signal for paraphrases. The production representation therefore
  uses `translation-v2-compact`, not names-only vectors.

## Options not adopted

* **Generic word segmentation (Jieba):** no improvement over character n-grams on
  the target query; EVE's own multilingual dictionary is more useful for unknown
  proper names and avoids a production NLP dependency.
* **LLM query rewriting/expansion:** extra latency, cost, and nondeterminism for
  anchors already available in the authorized glossary/SDE names.
* **Naive multi-query RRF:** reduced precision by giving every noisy dense lane
  equal weight. Entity evidence must remain dominant.
* **Learned sparse retrieval, SPLADE/ColBERT-style late interaction, or a new
  local cross-encoder:** potentially useful later, but they cannot repair target
  documents excluded before reranking. They need a representative labeled eval
  set and a new model/index lifecycle; the measured lexical/representation bugs
  should be fixed first.

These are targeted engineering probes, not a statistically valid retrieval
benchmark. Add real user queries with expected entities and hard negatives before
claiming broad quality improvements. Production remains Go; Python/Jieba/BM25 are
only experiment dependencies managed by `uv` in `.cache/uv`.
