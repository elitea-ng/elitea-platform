# The address of an old trigger ends (#4561, ADR-0069)

**What changed.** An address of the form `/api/v2/pipeline_trigger/{project}/{token}` (a trigger made before webhooks were their own resource) now answers one refusal, `401` with `{"error":"this webhook cannot be used"}`, for every call, with any method and with any text in the two places. It does not look anything up, does not say whether the trigger ever existed, does not redirect, and never answers with the web app. It is the answer that an address of a webhook that does not exist gets.

**What to do.** For each sender that still calls an old address, make a webhook for the same version (**Triggers and schedules**, then **Webhooks**), give the sender the new address and secret, and then revoke the old trigger. Run this before the upgrade: after it, the old address no longer works, and the refusal does not say why. A call to an old address that carries a secret is counted as a refused call in the access signals of the inbound plane (reason `trigger_unknown`), so the senders that were missed show there.

**What happens to the data.**

- The rows of the old table stay as evidence. Nothing reads them to serve a call.
- The vault entries of the old triggers (names that start with `pipeline_trigger__`) are deleted by the scheduled webhook sweep, a few minutes after the platform starts. The pass is safe to repeat and does not touch the secrets of webhooks or of any other feature. If the vault is down the pass fails and the next one tries again.
- The old routes that read and revoke a trigger (`/pipeline_triggers/...`) are still served in this release, for the revoke. They are removed in a later release.
