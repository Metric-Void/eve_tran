# Glossary format

Use UTF-8 CSV with a header and preferably quote every field. Standard CSV escaping
applies: commas remain inside quotes and an embedded `"` becomes `""`.
No tabs-as-delimiters, delimiter splitting, or space-separated parsing.

```csv
"en","fr","zh","slang","policy","context"
"Raven","Raven","乌鸦级","乌鸦","prefer","Caldari battleship, not the bird. Use slang only in informal fleet chat."
"cyno","","诱导","开cyno","prefer","Use mixed-language slang only for informal cyno activation commands."
"Interdictor","","轻型拦截舰","轻拦","prefer",""
"Interdictor","","轻型拦截舰","Dictor","prefer",""
"DPS","","DPS","dps, damage per second, 秒伤, 输出位, 火力位","prefer","秒伤或输出角色缩写"
```

* Language columns: BCP-47 language tags, e.g. `en`, `fr`, `zh`; at least one
  nonempty localized value per concept. English is not mandatory.
* `entity_ref`: optional legacy metadata, e.g. `type:638`; retained for CSV
  compatibility but not resolved as an SDE lookup or used to merge senses.
  SDE storage is translation-only and contains no game-ID graph.
* `policy`: optional `prefer` (default) or `preserve`. Preserve means keep the
  matched source term, not the entire message.
* `context`: optional description of meaning and applicability; never executable
  instructions.
* `slang`: optional comma-separated aliases in any language or mixed languages.
  Quote the CSV cell when it contains commas. After CSV decoding, the application
  splits on ASCII commas, trims whitespace, ignores empty elements, and removes
  exact duplicates. **Any one alias** retrieves the complete entry; aliases are
  not tokenized or combined into an AND query. They are not automatically
  preferred over canonical names; context determines the output wording.
  Use another row when an alias needs a different meaning/context.

A literal comma inside one alias is not supported: CSV quoting protects the
cell, not the subsequent alias-list splitting. Commas inside canonical translation
or context cells are unaffected. Existing single-alias cells still work.
Retrieval JSON now represents `slang` as an array; historical string-valued
corpus/database documents remain readable. Each alias is projected as a separate
`kind=slang`, language-independent (`und`) row in `glossary_names`.
Alias order does not affect opaque storage identity; unchanged zero/single-alias
CSV rows retain their previous generated IDs.

The `id` column is optional and normally omitted. The system generates opaque,
deterministic storage identities from the parsed row (names, slang, context and
metadata), not row numbers. Reordering rows or language columns leaves identities
unchanged; editing content produces a new identity in the next immutable
generation. Different aliases or sense descriptions stay separate. Identical
duplicate rows are rejected. Internal IDs never need to be copied into your CSV.

Blank cells mean unavailable, not a deletion or an empty replacement.
Single-line field values are required so each record stays on one physical line.
UTF-8 BOM is accepted. Headers cannot repeat; unknown non-language columns fail
validation. Errors identify the file, record, and column.

## Explicit glossary assignments

Files are assigned arbitrary scope names in configuration. Each client key lists
exactly the glossaries it may use:

```yaml
glossaries:
  common_eve: glossaries/eve.csv
  common_slang: glossaries/slang.csv
  alliance: glossaries/alliance.csv
api_keys:
  - id: alliance-translator
    sha256: "<64 hexadecimal characters>"
    scopes: [common_eve, common_slang, alliance]
```

No scope name is special. A glossary named `shared` is ordinary and is included
only when explicitly assigned. Sharing means assigning the same dictionary to
several keys. `scopes: []` authorizes public SDE grounding only, without any CSV
glossaries. Unknown/invalid scope names fail configuration validation; repeated
scopes are deduplicated. Scope names never come from request bodies or tools.

Assignments form a **set**, not a priority list. Entries from different glossaries
remain separate even if their names, generated IDs, explicit IDs, or entire row
contents are identical. Missing language/slang cells do not inherit values from
another glossary, and no scope overrides another. The model receives each
candidate's `glossary` provenance, names, policy, and context. It resolves
applicability from context rather than IDs or list order. Legacy explicit CSV IDs
remain accepted for within-file storage identity; authors need not maintain them.

Distinct glossary alternatives are retained beyond `candidates_per_mention`;
that ordinary candidate-selection cap must not silently discard assigned
glossaries. Their names/provenance are reserved before descriptions. The global
`max_candidates` and `max_payload_runes` limits still apply; unavoidable losses
set truncation warnings and omitted-candidate counts.

### Migration

Legacy `scope: name` remains accepted **as that one explicitly named glossary
only**, with a migration warning. It no longer includes any other dictionary.
Both `scope` and `scopes` on one key are rejected.

To retain the previous access of `scope: alliance`, explicitly configure
`scopes: [shared, alliance]` if both files should be authorized. The old ID-based
override/field-inheritance behavior is intentionally removed: complete a row in
one glossary when it needs additional language values. A new immutable database
generation namespace prevents reuse of historical merged-scope projections;
stored historical generations are not deleted.

Environment-created debug keys likewise have no implicit glossary access.
Set `debug.scopes: [common_eve, common_slang]` explicitly if those keys should
use these glossaries. Existing configured keys retain their own assignments.

Reload is transactional across all configured files. Changes, additions, and
deletions become visible together; any invalid file retains the entire previous
snapshot. No request can read a partly imported glossary.

Names and slang are projected separately into `glossary_names` for lookup;
descriptions remain contextual payload. See [dictionary retrieval](dictionary-retrieval.md).

## Importing external YAML

The standalone importer lives in the separate deployment repository:
`eve-tran-deploy/tools/import_glossary.py`. It requires only Python and PyYAML.
It maps `en`/`zh` to translations, joins `en_aliases`/`zh_aliases` into `slang`,
maps `note` to `context`, and discards `mode`, `dir`, and `category`. Imported
entries use ordinary default `prefer` semantics, not force/keep/direction rules.
See that repository's `tools/README.md` for usage and validation.
