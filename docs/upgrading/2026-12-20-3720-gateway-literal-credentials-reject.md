# The LLM gateway refuses plain-text provider credentials by default (#3720, #2964, #3719)

**What changes.**

- `ELITEA_GATEWAY_LITERAL_CREDENTIALS` now defaults to `reject`. Unset or empty, the
  LLM gateway refuses a provider credential that holds its secret in plain text:
  the request gets `400 literal_provider_credential`, and the log line carries the
  configuration id, never the value. A credential kept in the project vault as a
  `{{secret.NAME}}` reference is not affected. `accept` stays as an explicit
  opt-out for one more release.
- The chart's `llmGateway.env.ELITEA_GATEWAY_LITERAL_CREDENTIALS` is `reject`.
- The end-to-end and standalone stacks hold no plain-text provider credential: the
  seed writes credentials through the API, which stores the key in the project
  vault, and the one SQL-seeded credential row of the end-to-end stack holds a vault
  reference.

**Who is affected.** Every deployment with an AI provider configuration that still
holds its key in plain text. Since the release that added the seal at start-up,
elitea-main moves the declared secret fields into the project vault on every start,
so most rows are already sealed. A row that stays (a field the type does not declare
secret, or a type the release does not describe) is refused after this upgrade.

**Check first.** The Access posture item `plaintext_provider_credentials` (it should
pass), and the gateway metric
`elitea_gateway_literal_credentials_total{outcome="accepted"}` (it should not grow).
`elitea-main plaintext-credentials report` lists the rows; `seal --apply` moves them.

**Rollback.** Set `llmGateway.env.ELITEA_GATEWAY_LITERAL_CREDENTIALS: "accept"` (Compose
`ELITEA_GATEWAY_LITERAL_CREDENTIALS=accept`) and restart the gateway.

No migration.
