# EVE Tran

Translate EVE Online chat without losing the meaning of ship names, places, or
fleet slang.

EVE Tran combines official multilingual names from the Static Data Export (SDE)
with your own glossary. It finds relevant terms throughout a message and gives
them to the translation model before it answers. The model uses the surrounding
context to distinguish a Raven battleship from a raven, or Jita from a guitar.

## What it supports

- **Official EVE terminology:** optional SDE downloads and automatic updates.
- **Your own names and slang:** simple CSV glossaries, shared or private per client.
- **Whole-message matching:** exact and fuzzy name lookup, with context allocated
  across mentions rather than just the first few terms.
- **Multiple providers:** OpenAI-compatible endpoints, OpenRouter, and Anthropic.
- **A translation API and debug workbench:** Swagger documentation, glossary
  lookup tools, and inspectable request traces.
- **Live reload:** update configuration and glossaries without interrupting
  requests. Invalid reloads leave the previous configuration active.

Terminology lookup runs locally—no embedding service or background model indexing
is needed. Translation sends source text and relevant terminology to your chosen
LLM. Optional per-mention reranking uses a separately configured provider.

**Status: working, but not yet production-ready.** The three reference
translations pass with the configured aliases, and retrieval covers all 72 terms
in a long-message test. CI runs database-backed race tests and builds a
smoke-tested production image. Broader translation-quality evaluation, load
testing, and deployment hardening are still needed.

## Quick start

Use Docker Compose for the application and PostgreSQL. For a host-only run,
you need Go 1.26 or newer.

### 1. Configure the translator

If you do not already have a configuration file:

```sh
cp config.example.yaml config.yaml
```

The example deliberately starts with translation disabled. In `config.yaml`:

1. Enable `llm` and set your provider, endpoint, and model.
2. Set `llm.api_key_env` to the **name** of the environment variable containing
   your provider key, or use `api_key_file`.
3. Configure a client API key as described below.

Provider credentials can be exported or stored in a private `.env` file;
see [`.env.example`](.env.example). Do not commit real configuration or secrets.
Relative glossary and credential-file paths resolve from `config.yaml`.

### 2. Create a client API key

This is a separate key for callers of **your translator**, not your LLM provider:

```sh
export TRANSLATOR_API_KEY="$(openssl rand -hex 32)"
printf %s "$TRANSLATOR_API_KEY" | shasum -a 256
```

Add the resulting digest to `config.yaml`:

```yaml
api_keys:
  - id: local
    sha256: "<the SHA-256 digest>"
    scopes: [shared]
```

Clients send the original key; the server stores only its hash.

Translation behavior lives in `llm.system_prompt` in `config.yaml`. The example
includes the full EVE terminology and language policy; edit it to suit your use.
An enabled provider requires a nonempty prompt.

Token/tool/repair budgets accept `-1` to remove the application limit. Tool
budgets of `0` disable lookups; repair attempts of `0` disable repairs.
The request timeout and provider limits still apply.
See [budget semantics](docs/structured-output.md#token-tool-and-repair-limits).

### 3. Start and translate

```sh
docker compose --profile app up -d --build
```

Open **http://127.0.0.1:8080/docs** for the interactive API documentation, or:

```sh
curl http://127.0.0.1:8080/v1/translate \
  -H "Authorization: Bearer $TRANSLATOR_API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"text":"Move the Raven to Jita.","target_language":"zh"}'
```

Enable `sde.enabled` to include official EVE names. Downloads make no model calls;
until the initial dataset is available, translations use the glossary and return
an SDE-unavailable warning. `/readyz` waits for initial SDE synchronization when
enabled. Without SDE, the translator can run with just your glossary.

For a host-only run instead of Compose:

```sh
go run ./cmd/eve-tran -config config.yaml
```

PostgreSQL is optional for glossary-only host runs and required for SDE ingestion.
Before deploying beyond localhost, configure a strong database password, TLS,
and rate limits; see [deployment](docs/deployment.md).

## Control tone and document style

The optional API `instructions` field adds per-request guidance to the configured
system prompt:

```json
{
  "text": "Move the Raven to Jita.",
  "target_language": "zh",
  "instructions": "This is a fleet chat message. Use concise, informal wording."
}
```

For an article, try “This is a public alliance article. Use a polished, moderately
formal tone.” Guidance is limited to 2,000 characters and does not replace the
base prompt, target language, or API output contract. The debug workbench includes
the same field. See [prompt configuration](docs/prompts.md).

## Add your terminology

CSV files do **not** need an `id` column. For example:

```csv
en,zh,slang,context
Interdictor,轻型拦截舰,轻拦,Fleet role
Interdictor,轻型拦截舰,Dictor,Fleet role
Maulus Navy Issue,毛鲁斯海军型,海毛鲁斯,Prefer the short nickname in informal Chinese chat
```

Use language-code columns for translations and a quoted, comma-separated `slang`
cell for equivalent aliases. Any single alias can retrieve its entry; use separate
rows for different senses. Context helps the model choose the right sense; matches are not blind
text replacements. Internal IDs are generated automatically.

Assign CSV paths under `glossaries` in configuration. Every client receives the
explicitly assigned glossary set; no dictionary (including one named `shared`)
is included automatically. Cross-glossary duplicates remain independent candidates
with provenance rather than overriding each other. See [scope configuration and migration](docs/glossaries.md#explicit-glossary-assignments).
See [glossary format and scoping](docs/glossaries.md).

After saving configuration or CSV changes:

```sh
docker compose --profile app kill -s HUP app
```

Listener/database changes require a restart. Environment-variable changes also
require restarting the process; Compose must recreate containers to inject new
values.

## Debug and develop

```sh
docker compose --profile debug up -d --build debug adminer
```

- **Workbench:** http://127.0.0.1:8081/ — use a translator client key.
- **Debug API / Swagger:** http://127.0.0.1:8082/docs
- **Database UI:** http://127.0.0.1:8083/

The debug profile has its own persistent database. Traces can contain source text
and glossary data; keep the workbench private. See [debugging](docs/debugging.md).

Run the full race-enabled suite, including PostgreSQL integration tests:

```sh
docker compose --profile test run --build --rm tests
docker compose --profile test stop db-test
```

No paid provider calls run by default. For quick host checks, use
`go test ./...` and `go vet ./...`; database tests skip without a test database.
When changing the OpenAPI contract, regenerate bindings with `go generate ./api`.

### Continuous integration

[GitHub Actions](.github/workflows/ci.yml) checks formatting, dependencies, vet,
and database-backed race tests. After tests pass, it builds and health-checks the
non-root production images for `linux/amd64` and `linux/arm64`, each with a
downloadable image artifact.
It runs on pull requests, `main`, `v*` tags, and manual dispatch.
Trusted `main` and version-tag runs also publish the tested image to GitHub
Container Registry (GHCR) under shared multi-platform tags; pull requests never
publish. Docker automatically selects the host architecture.
See [image tags and artifact usage](docs/deployment.md#github-actions).

## Further reading

- [Configuration example](config.example.yaml)
- [Glossary format](docs/glossaries.md)
- [System prompt and request guidance](docs/prompts.md)
- [Dictionary matching and limits](docs/dictionary-retrieval.md)
- [Debugging and provider settings](docs/debugging.md)
- [Diagnosing 502s and failure logging](docs/logging.md)
- [Deployment and live tests](docs/deployment.md)
- [Architecture](docs/architecture.md)
- [Structured output](docs/structured-output.md)
- [Optional OpenRouter server tools](docs/server-tools.md)
