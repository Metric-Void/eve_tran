# Dictionary retrieval probes

Development-only scripts; production has no Python dependency.
See [dictionary retrieval](../../docs/dictionary-retrieval.md).

## Corpus and algorithm evaluation (no provider calls)

```sh
UV_CACHE_DIR="$PWD/.cache/uv" uv run experiments/retrieval/termbase.py \
  --export-corpus .cache/termbase-corpus.json
EVE_TRAN_DICTIONARY_CORPUS="$PWD/.cache/termbase-corpus.json" \
  go test -count=1 -run TestRealCorpusEvaluation -v ./internal/termbase
```

`termbase.py` reads the active debug SDE and latest imported glossary generation
for `--scope` (default `shared`). Pin a historical experiment explicitly with
`--sde-generation` and `--glossary-generation`. It does not load private
configuration, use vector caches, make provider calls, or write to PostgreSQL.
Corpus/report exports stay in ignored `.cache/`.

`--alias-ablation` explicitly supplies aliases from `termbase_cases.json`; it
never writes them to CSV or counts them as inferred. The actual glossary now
contains these aliases, so reproducing the original unaugmented comparison
requires pinning the earlier glossary revision.

The Go evaluator runs the production matcher; the Python algorithm is only a
prototype. Both test the reference examples and a 72-name paragraph.

Old vector/representation probes and their runtime have been removed. Historical
findings remain in Git and `docs/dictionary-retrieval-plan.md`; raw reports and
cached vectors were not deleted.

## Bounded live translation (can incur charges)

```sh
EVE_TRAN_CLIENT_KEY='<client key>' uv run experiments/retrieval/smoke.py --max-cases 3
```

This invokes the running debug API with the actual configured glossary/model.
Default: one case; maximum: three. Tools/reranking follow active configuration.
Use `--case small_ship_fleet` to check only the fleet example.
Use `--instructions "Alliance article; use a moderately formal tone."` for
request-local guidance; the configured `llm.system_prompt` remains the base policy.
Private credential-redacted traces are saved only to ignored `.cache/`.

`TestDictionaryAliasLiveSmoke` separately tests an explicitly supplied in-memory
alias fixture, without modifying real CSVs. It is opt-in via
`EVE_TRAN_DICTIONARY_LIVE_CONFIG` and `EVE_TRAN_DICTIONARY_CORPUS`, not the normal
suite. It must not be mistaken for a real-glossary or inferred-alias result.
