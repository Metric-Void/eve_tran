# eve-tran

An EVE Online translator built with Go, Gin, and Eino. Official SDE localization
and user-maintained terminology ground translations through automatic
retrieval and read-only lookup tools.

## Status

Gin/OpenAPI API, reloadable configuration, scoped CSV glossaries (including
language-agnostic slang), and Eino translation with bounded terminology tools.
Output strategy is automatic; tool-less models can still use upfront retrieval.
PostgreSQL/pgvector stores versioned glossaries and optional flat SDE translation
documents (localized names and context, not an EVE entity graph).
**Dictionary-first retrieval is now the default:** separate multilingual name
indexes, exact/fuzzy source mentions and coverage-first candidate groups;
descriptions are disambiguation payload, not name-search keys.
See [dictionary retrieval](docs/dictionary-retrieval.md).
SDE synchronization is opt-in and makes no model calls; a full public import is
verified. Independently configured embeddings support resumable indexing and
experimental hybrid lexical/vector retrieval. Embeddings are not required for
dictionary lookup, are disabled by default, and can incur
costs when enabled. **Live translation-quality evaluation remains pending.**
Responses warn when SDE grounding is unavailable. Not production-ready.

## Run

Requires Go 1.26 or newer.

```sh
cp config.example.yaml config.yaml
go run ./cmd/eve-tran -config config.yaml
```

The example starts with translation disabled. To enable it, configure `llm`,
put the credential in `.env` under the variable named by `api_key_env` (or export
it), and add the SHA-256 hash
of a randomly generated client API key to `api_keys`. Never commit real secrets.
Configuration and glossary paths are relative to the configuration file.
`godotenv` loads an optional `.env` beside that file at startup without overwriting
existing environment variables. See `.env.example`; keep real `.env` mode `0600`.
Restart after changing `.env` values. Compose injects them directly and containers
disable file loading with `EVE_TRAN_DOTENV=0`.

For example, generate a client key with `openssl rand -hex 32`, then hash its exact
value (no trailing newline) with `printf %s "$TRANSLATOR_API_KEY" | shasum -a 256`.
Put only the resulting digest in `api_keys[].sha256`; clients send the original key.

* `GET /healthz`: process liveness
* `GET /readyz`: provider/database readiness; waits for SDE bootstrap when enabled
* `GET /docs`: Swagger UI (loads pinned assets from a CDN)
* `GET /openapi.yaml`: API specification
* `POST /v1/translate`: authenticated translation

```sh
curl http://localhost:8080/v1/translate \
  -H "Authorization: Bearer $TRANSLATOR_API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"text":"Move the Raven to Jita.","target_language":"zh"}'
```

Send `SIGHUP` to reload configuration, provider settings, and glossary files
atomically. Invalid reloads keep the previous snapshot. Listener changes require
a restart. Input text and glossary context are sent to the configured LLM;
request bodies and credentials are not logged.

## Development

For an isolated database and a local API trace workbench:

```sh
docker compose --profile debug up -d --build debug
```

Open **http://127.0.0.1:8081/** and use a configured client API key (not a provider
key). Embeddings follow `embedding.enabled` in `config.yaml`. See [debugging](docs/debugging.md)
for a temporary debug-only key, embedding configuration, trace privacy, and
provider-specific reasoning settings.

```sh
docker compose --profile test run --build --rm tests
```

Compose runs PostgreSQL/pgvector integration tests against an isolated ephemeral
database. No billable model requests run by default. For quick host-only checks:

```sh
go generate ./api
go test ./...
go vet ./...
```

The OpenAPI specification is the API source of truth; generated Go code is
included alongside it. See [architecture](docs/architecture.md),
[step-by-step plan](docs/plan.md), [glossaries](docs/glossaries.md),
[Compose deployment and live testing](docs/deployment.md), and
[tool-based structured output](docs/structured-output.md).

On Go 1.27, the current Eino JSON dependency warns and falls back to
`encoding/json`; the service and tests still work. Go 1.26 is the baseline.
