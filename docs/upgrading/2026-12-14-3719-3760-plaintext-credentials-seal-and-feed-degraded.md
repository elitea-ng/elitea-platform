# Plain-text provider credentials: sealed at start-up, a posture check and a gateway counter (#3719); live feed degraded frame (#3760)

**What changed.**

- Each start, elitea-main now moves the secret fields of AI provider
  configuration rows (section `ai_credentials`) that still hold a plain-text
  value into the project vault, with the step of
  `elitea-main plaintext-credentials seal --apply`: one row per transaction,
  a field that already holds a `{{secret.NAME}}` reference skipped, one
  replica at a time. It logs counts only. A row it cannot move (an
  undeclared credential field, a type this release does not describe, a
  declared field that is not secret) stays as it was. No migration.
- The Access posture has a new warn check `plaintext_provider_credentials`:
  the number of those rows that still hold a credential outside the vault,
  per project, never a field name or a value.
- The gateway has a new counter
  `elitea_gateway_literal_credentials_total{outcome="accepted|rejected"}`,
  one per selected provider credential row that holds a plain-text secret.
  It has no project, row or value label.
- The security signal live stream sends a typed `security_signal.degraded`
  event (`{"reason": "publish_failing" | "subscription_down"}`) when it opens
  and on every heartbeat while the replica serving it has failed to publish a
  frame with none published since (for five minutes at most), or its
  connection to the live-update server is down. The admin Signals list then
  reads again every two minutes and says so, and stops when the frames flow.
  A client that does not know the event ignores it.

**Who is affected.** Every install: the seal runs on its own. Installs that
put `ELITEA_GATEWAY_LITERAL_CREDENTIALS=reject` in their plans (a later release
changes the default). Installs that manage their own NATS permissions: the
Signals list now says when the feed cannot publish. API clients of the access
posture see one more check id; clients that render an unknown id from `text`
need no change. Clients of the signal stream see one more event name.

**What to do.** Nothing on upgrade. To keep the old behaviour, set
`main.env.ELITEA_SEAL_PLAINTEXT_CREDENTIALS_ON_START` to `false` (any value
other than `true` or `false` also leaves the seal off and is logged). The seal
needs the vault key elitea-main already uses; without one the rows stay
listed. Rolling back needs no step: a release before this one resolves a
sealed row the same way. Before moving `llmGateway.env.ELITEA_GATEWAY_LITERAL_CREDENTIALS`
to `reject`, check that `plaintext_provider_credentials` lists only rows you know the gateway does not judge (an undeclared field) and that
`elitea_gateway_literal_credentials_total{outcome="accepted"}` has stopped
growing.
