# Glossary format

Use UTF-8 CSV with a header and preferably quote every field. Standard CSV escaping
applies: commas remain inside quotes and an embedded `"` becomes `""`.
No tabs-as-delimiters, delimiter splitting, or space-separated parsing.

```csv
"id","en","fr","zh","slang","entity_ref","policy","context"
"raven_ship","Raven","Raven","乌鸦级","乌鸦","type:638","prefer","Caldari battleship, not the bird. Use slang only in informal fleet chat."
"cyno","cyno","","诱导","开cyno","","prefer","Use mixed-language slang only for informal cyno activation commands."
```

* `id`: required stable concept/sense identifier; unique within a file.
* Language columns: BCP-47 language tags, e.g. `en`, `fr`, `zh`; at least one
  nonempty localized value per concept. English is not mandatory.
* `entity_ref`: optional legacy metadata, e.g. `type:638`; retained for CSV
  compatibility but not resolved as an SDE lookup or used to merge senses.
  SDE storage is translation-only and contains no game-ID graph.
* `policy`: optional `prefer` (default) or `preserve`. Preserve means keep the
  matched source term, not the entire message.
* `context`: optional description of meaning and applicability; never executable
  instructions.
* `slang`: optional surface form in any language or mixed languages. Searchable,
  but not automatically preferred over canonical names. Context determines whether
  the model should emit it. This is one string, not a delimiter-separated alias list.

Blank cells mean unavailable, not a deletion or an empty replacement.
Single-line field values are required so each record stays on one physical line.
UTF-8 BOM is accepted. Headers cannot repeat; unknown non-language columns fail
validation. Errors identify the file, record, and column.

Files are assigned to scopes in configuration. API keys select one user scope;
`shared` is always included. Scope names never come from request bodies or tools.
Across scopes, a matching user concept ID overrides only its nonempty language
values; absent values fall back to shared values. Context and policy follow the
user record; a blank user slang cell inherits shared slang. Do not reuse a concept
ID for a different sense.

Reload is transactional across all configured files. Changes, additions, and
deletions become visible together; any invalid file retains the entire previous
snapshot. No request can read a partly imported glossary.

Aliases and a separate alias table are deferred until the canonical format and
retrieval evaluation are established.
