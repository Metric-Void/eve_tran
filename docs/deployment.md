# Docker Compose development, testing, and deployment

## GitHub Actions

`.github/workflows/ci.yml` runs on pull requests, pushes to `main`, `v*` tags,
and manual dispatch:

1. Formatting/module checks, `go vet`, and the race-enabled Go suite against
   PostgreSQL 17/pgvector, including real migration and scope-isolation tests.
2. After tests pass, build the Dockerfile's non-root `runtime` target for
    `linux/amd64` and `linux/arm64`, each on a native GitHub-hosted runner, and
    health-check both with read-only public configuration.
3. Upload seven-day artifacts named `eve-tran-linux-amd64-<commit>` and
   `eve-tran-linux-arm64-<commit>`.
4. On trusted `main` / `v*` runs, publish those exact tested images to
   `ghcr.io/<owner>/<repository>` (lowercase) and assemble multi-platform tags.
   Publishing waits for both architecture builds to pass.

Actions are pinned by commit. Test/build jobs have read-only repository
permissions and no provider secrets; paid live tests do not run. A separate
publish job alone receives `packages: write` and logs in using `GITHUB_TOKEN`.
Pull requests build artifacts but never publish or receive package-write access.
Manual runs publish only when targeting `main` or a `v*` tag.

For this repository, the image is `ghcr.io/metric-void/eve_tran`:

| Tag | Meaning |
| --- | --- |
| `latest`, `main` | Latest successful `main` build |
| `sha-<full commit>` | Commit-specific image; recommended for pinned deployments |
| `v1.2.3`, `1.2.3` | Image built from the matching version tag |

All shared tags contain both architectures; Docker/Coolify chooses the matching
image automatically. Architecture-specific staging tags are
`sha-<full commit>-amd64` and `sha-<full commit>-arm64`. The publish job combines
their registry digests without rebuilding or executing the images.

Packages appear only after the updated publish job successfully pushes.
Publishing needs the repository's Actions token to have package-write access;
organization policies or an existing package's access settings can restrict it.
New packages are commonly private. Make the package public deliberately, or
authenticate deployment hosts with a token allowed to read it (`read:packages`,
with any required organization authorization). No registry PAT is needed in CI.

Artifacts are still available even on PR runs.
Download/extract the artifact matching your machine's architecture and load it locally:

```sh
docker load --input eve-tran-image.tar
docker image inspect eve-tran:sha-<commit>-arm64  # Or -amd64 for that artifact.
```

The artifact contains only the production image, not configuration or credentials.
Mount your deployment configuration and supply credentials separately as below.

## Local debug interface

```sh
docker compose --profile debug up -d --build --wait debug adminer
```

Workbench: **http://127.0.0.1:8081/**; API/Swagger:
**http://127.0.0.1:8082/docs**; Adminer: **http://127.0.0.1:8083/**.
The debug profile owns a persistent database separate from the app and tests.
See [debugging](debugging.md) for client keys, trace privacy, and reasoning.
Startup imports CSVs and builds dictionaries; SDE sync follows YAML and makes
no provider calls. Status/page loads do not run translations or reranking.

## Deterministic tests

```sh
docker compose --profile test run --build --rm tests
```

The race-enabled Go suite exercises real PostgreSQL migrations, transactional
name projections, scope isolation, pinned generations, and dictionary retrieval.
The tmpfs test database has no provider credentials or application data. Each
integration test removes only its unique schema. Host `go test ./...` is useful
for quick checks, but SQL tests skip without `EVE_TRAN_TEST_DATABASE_URL`.

After verification, stop only the test database:

```sh
docker compose --profile test stop db-test
```

Never use `docker compose down -v` for test cleanup: it would remove persistent
application/debug volumes too.

## Opt-in provider smoke

```sh
docker compose --profile live run --build --rm live
```

This loads the configured OpenRouter model and uses isolated public fixtures,
not private CSVs or the application database. It makes at most two generation
requests with at most 512 output tokens each. Reasoning, tools, reranking,
repairs, and SDE downloads are disabled. There are no model switches or network
retries. Auto-output capability discovery is public and non-billable.
A failed first case stops the test.

Checks cover translation with glossary names and exact-original passthrough,
not broad quality. Provider refusals, rate limits, or credit exhaustion fail.
Optional flags:

* `-e EVE_TRAN_LIVE_MAX_CASES=1`: one case.
* `-e EVE_TRAN_LIVE_CASE=translated` or `unchanged_target_language`: select a case.
* `-e EVE_TRAN_LIVE_OUTPUT_STRATEGY=terminal_tool`: explicit strategy override.
* `-e EVE_TRAN_LIVE_SHOW_OUTPUT=1`: inspect exact public-fixture outputs/tool data.

For actual configured-glossary reference checks through a running debug API:

```sh
EVE_TRAN_CLIENT_KEY='<client key>' uv run experiments/retrieval/smoke.py --max-cases 3
```

This can incur chat/rerank charges under the active configuration. It saves
private redacted traces to ignored `.cache/`, never Git. Normal tests skip all
live provider checks.

## Application package

1. Prepare `config.yaml`, CSVs, and provider credentials using
   `config.example.yaml`. Do not overwrite existing local configuration.
2. Use a strong URL-safe `POSTGRES_PASSWORD`; defaults are local-only.
3. Start the app:

   ```sh
   docker compose --profile app up -d --build
   ```

4. Visit `http://127.0.0.1:8080/docs`; check `/healthz` and `/readyz`.
5. Reload CSV/provider/retrieval changes:

   ```sh
   docker compose --profile app kill -s HUP app
   ```

Listener/database changes require restart. Migrations run under an advisory lock.
`database.connect_timeout` defaults to 10 seconds; the independent
`database.migration_timeout` defaults to two minutes for historical backfills.
Initial installation needs extension/table creation permissions; production
role separation remains hardening work.

The app runs non-root with a read-only filesystem. Compose sets
`EVE_TRAN_DATABASE_URL` and `EVE_TRAN_LISTEN`; the database has no published port.
HTTP ports bind to host loopback; use approved TLS/rate-limiting ingress remotely.

Set `EVE_TRAN_CONFIG_DIR` to a dedicated directory for deployment, containing only
configuration, glossaries, and required secret files. The directory bind mount
keeps atomic file replacement visible to reloads. Ensure non-root read access,
without making credentials world-readable.

`llm.api_key_env` is a variable **name**, not a token. Alternatively use
`api_key_file`. Host startup loads optional adjacent `.env` without overriding
process variables. Compose reads host `.env`, injects
`OPENROUTER_API_KEY`, `OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, and `RERANK_API_KEY`,
and disables container dotenv loading. Use files or extend Compose for custom
credential variables. Restart after environment changes.
`config.yaml`, `.env`, private CSVs, and secret files are excluded from image
builds and must not be printed or committed.
See [structured output](structured-output.md) for capabilities/output controls.
See [failure logging](logging.md) for request-correlated upstream responses,
validation errors, model output, and optional prompts in trusted server logs.

If startup reports an empty credential, check the **exact** variable named by
`llm.api_key_env` (or `rerank.api_key_env`) in the running app container's runtime
environment. Provider, translator client, and database keys are separate.
Coolify must supply provider credentials at runtime, not just build time;
recreate/redeploy after changing them. Compose disables app-side dotenv loading,
and forwards only the provider variables listed above unless you extend its
environment mapping. New errors distinguish unset variables, empty variables,
and empty credential files without showing values or private file paths.

## Optional per-mention reranking

```yaml
retrieval:
  rerank_ambiguous: true
  max_rerank_groups: 4
  rerank_window_runes: 128
  candidates_per_mention: 3
rerank:
  enabled: true
  endpoint: https://rerank.example/v1/rerank
  model: multilingual-reranker
  api_key_env: RERANK_API_KEY
  timeout: 5s
```

The Cohere-compatible endpoint accepts `model`, `query`, `documents`, `top_n`;
responses supply `results[].index` / `relevance_score`.
It is independent of the chat endpoint and can omit credentials for a trusted
self-hosted service. Only authorized candidate indices are accepted.
It ranks ambiguous groups with local source context, not unrelated terms against
a global mean. Malformed output/timeouts fail explicitly; disabled mode makes
no rerank calls. All application limits live in the `retrieval` group settings,
not redundant `rerank.candidate_limit` / `rerank.top_n` YAML.

## Official translation data

Enable `sde.enabled` with PostgreSQL. Download/record/time limits and supported
tables appear in `config.example.yaml`. `npcStations` is unsupported because it
lacks localized names. SDE streaming/flattening makes no model calls or local
file writes. Source relationships are transient context inputs, not stored game
graphs. Subsequent checks run hourly by default, reusing unchanged tables.

On an empty database, `/readyz` returns `sde_unavailable` until initial sync.
Translations can use glossary data with `sde_grounding_unavailable`. After sync,
readiness is `dictionary_sde`; with SDE disabled it is `dictionary_glossary`.
Readiness checks configuration/database/bootstrap, not model availability or
translation quality.
SDE reloads and sync failures preserve last-good immutable request snapshots.
Table/origin changes require a generation for that selection.
Historical generations remain until a safe pruning tool exists.

The separate public-download smoke uses a temporary test schema and no providers:

```sh
docker compose --profile test run --build --rm -e EVE_TRAN_SDE_SMOKE=1 tests \
  go test -run '^TestSDEPublicImport$' -count=1 -v -timeout 20m ./internal/postgres
```

## Upgrade from experimental retrieval

Remove `embedding`, `retrieval.mode`, `rerank.candidate_limit`, and `rerank.top_n`
from YAML. They are rejected by strict configuration loading.
Embedding clients, background indexing, vector/RRF queries, SQL token search,
and ship-suffix heuristics have been removed. See [dictionary retrieval](dictionary-retrieval.md)
for the replacement and measurements.
No vector recalculation or deletion is needed. The Compose PostgreSQL image
still includes pgvector because immutable historical migrations declare vector
tables; existing caches remain untouched.

## Current limits

The three real reference examples pass after explicit glossary aliases were
added. This is not a broad quality benchmark or production load test. Ambiguous
ordinary words, missing slang, language classification, and semantic accuracy
still depend on model judgment. Unwanted commentary can pass structural
validation; reviewed evaluation and deployment hardening remain necessary.
