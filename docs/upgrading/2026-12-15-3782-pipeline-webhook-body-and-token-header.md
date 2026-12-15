# Pipeline webhooks: the body reaches the run, and `X-Webhook-Token` is accepted (#3782)

**What changed.** An inbound trigger that starts a PIPELINE now reads the
request body, as it already did for an agent.

- The first message of the run is `[Webhook triggered: <provider>]` (`custom`
  when the trigger has no provider), where it used to be empty. A caller's own
  `input` still wins and is passed as written.
- When there is no `input` and the call has a text body, the body follows the
  label inside the same untrusted-data envelope an agent gets: escaped so it
  cannot close the fence, cut at 64 KiB, and marked as data and not
  instructions. The conversation meta records `input_source: payload`. A body
  that is not UTF-8 text, or that holds a NUL character, is left out and does not
  refuse the call.
- `X-Webhook-Token` is accepted as a secret carrier for a bearer trigger, after
  `Authorization: Bearer`, `X-Elitea-Trigger-Token` and `X-Gitlab-Token`, and
  before the `token` query parameter. It is compared in constant time like the
  others. A wrong secret is still `401`.

**Who is affected.** Pipelines started by a webhook that has a body. A
pipeline entry node that read an empty input on a webhook run now sees the
label line (and the body, if there is one).

**What to do.** Nothing is required. If a pipeline compared the first message
with an empty string, change it to ignore the `[Webhook triggered: ...]` line.
No API contract, migration or setting changes.
