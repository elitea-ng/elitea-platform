# Pipeline suites

Toolkit integration tests written as pipelines. Each test is a pipeline YAML that
calls a real toolkit against a real system (Jira, ADO, GitHub, …) and ends with a
validator that sets `test_passed`. The pipeline engine is tested on the way.

One corpus, two runners:

| Mode | Runner | What it proves | When |
|------|--------|----------------|------|
| local | `services/elitea-worker-rust/src/agents/pipeline_suites_local_tests.rs` (Rust test, the worker's own process) | the worker's toolkits and pipeline engine against the real external systems, before merge | on demand from a branch (`pipeline-suites.yml`, mode `local`); PR wiring later |
| remote | `scripts/pipeline-suites/run_remote.py` (stdlib Python + PyYAML) | the whole platform (main, worker, gateway, storage) together, on a deployed env or branch | after merge, regression, on demand (`pipeline-suites.yml`, mode `remote`) |

The corpus is `testdata/pipeline-suites/`:

```
suites/<suite>/pipeline.yaml   # setup: credential, toolkit, toolkit_invoke steps; env_mapping
suites/<suite>/tests/*.yaml    # one pipeline per test
configs/*.json                 # toolkit settings referenced by the setup steps
```

Ported from `elitea-sdk/.elitea/tests/test_pipelines/suites`.

## Toolkit credentials (both modes)

Read from the process environment, or from an env file (`--env-file` /
`ELITEA_PIPELINE_SUITES_ENV_FILE`). Names are those the suites' `${VAR}` use:

`ADO_ORGANIZATION_URL ADO_PROJECT ADO_TOKEN ADO_REPOSITORY_ID`
`CONFLUENCE_BASE_URL CONFLUENCE_USERNAME CONFLUENCE_API_KEY`
`GIT_TOOL_ACCESS_TOKEN`
`JIRA_BASE_URL JIRA_USERNAME JIRA_API_KEY`
`POSTMAN_API_KEY POSTMAN_COLLECTION_ID`
`XRAY_BASE_URL XRAY_CLIENT_ID XRAY_CLIENT_SECRET`
`SHAREPOINT_CLIENT_ID SHAREPOINT_CLIENT_SECRET SHAREPOINT_SITE_URL`
`ZEPHYR_ESENTIALS_KEY`

In GitHub Actions they are repository secrets prefixed `AT_`
(see `.github/workflows/pipeline-suites.yml`). Never commit an env file.

## Local mode

Runs in the worker's test binary: no platform, no containers except a disposable
Postgres (write tools need the effect journal; without it only read tools run).
Model calls are forwarded to an OpenAI-compatible `/llm/v1/chat/completions` of
any Elitea environment. The artifact store the attachment/image tools borrow is
an in-process fake.

```bash
docker run -d --name pipeline-suites-pg -e POSTGRES_PASSWORD=postgres -p 55432:5432 postgres:18
cd services/elitea-worker-rust
ELITEA_TEST_DATABASE_URL='postgres://postgres:postgres@localhost:55432/postgres?sslmode=disable' \
ELITEA_PIPELINE_SUITES=jira,ado \            # or "all"
ELITEA_PIPELINE_SUITES_TESTS=JR01,AD03 \     # optional
ELITEA_PIPELINE_SUITES_MODEL_URL=https://<env> \
ELITEA_PIPELINE_SUITES_MODEL_TOKEN=<PAT> \
ELITEA_PIPELINE_SUITES_MODEL_PROJECT=<project id> \
ELITEA_PIPELINE_SUITES_MODEL=<model name> \
ELITEA_PIPELINE_SUITES_ENV_FILE=<path to env file> \
ELITEA_PIPELINE_SUITES_REPORT=report.txt \   # optional, one line per suite appended
ELITEA_PIPELINE_SUITES_JUNIT=local.xml \     # optional
ELITEA_PIPELINE_SUITES_LOG=warn \            # optional worker logs (tracing filter)
cargo test --locked --lib agents::pipeline_suites_local_tests::pipeline_suites_local -- --exact --nocapture
```

Without `ELITEA_PIPELINE_SUITES` the test returns at once, so it is inert in the
normal `cargo test` run.

Not in local mode: tests with a `code` node (the sandbox is a platform service).
They are counted as "remote only" in the report line.

## Remote mode

```bash
ELITEA_URL=https://<env> ELITEA_PROJECT_ID=<id> ELITEA_TOKEN=<PAT> \
python3 scripts/pipeline-suites/run_remote.py jira [JR01 JR03] \
  --env-file <path> --report report.txt --junit jira.xml
```

Creates credentials (kept), toolkits, pipelines and conversations named
`autotest_pipesuite*`, runs each test through the messages + SSE API and cleans
up. Detailed logs: `$PIPELINE_SUITES_LOG_DIR` (default `pipeline-suites-logs/`).
Exit code 0 all passed, 1 some failed, 2 setup or usage error.

## Report line (both modes)

```
2026-12-24 10:00 | jira (local) | passed=26 failed=2 total=28 | failed: JR06,JR12 | remote only (code node): 0
```

## GitHub Actions

`.github/workflows/pipeline-suites.yml`, manual only (Actions → Pipeline suites →
Run workflow). Inputs: `mode` (remote/local), `target` (DEMO/DEV), `suites`
(`all` or a list), `exclude_suites`, `tests`, `model` (local mode override) and
`ref` (the branch, tag or SHA of this repository to test).

No GitHub Environments are used. A target is a set of repository secrets with
its name as the suffix:

| Secret | Remote mode | Local mode |
|--------|-------------|------------|
| `ELITEA_URL_<TARGET>` | platform under test | where `/llm/v1` is called |
| `ELITEA_PROJECT_ID_<TARGET>` | project the suites run in | project the model calls are billed to |
| `ELITEA_TOKEN_<TARGET>` | PAT for the API | PAT for `/llm/v1` |
| `ELITEA_MODEL_<TARGET>` | not used | model name (or the `model` input) |

Toolkit credentials are the `AT_*` secrets listed in the workflow's
top-level `env:`. Adding a target is one more `options` entry for `target` and
its four secrets.
