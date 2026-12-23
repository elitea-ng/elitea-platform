# Main: how a confirmation reaches the person of an agent (#3823, ADR-0064)

**What changed.** `apply_plan` on a plan that waits for its person answers in the way
of the client's protocol version: a form or a page request in `2026-07-28`, the error
`-32042` or the console link in `2025-11-25`, and the console link in `2025-06-18`.

**Migration.** Shared `0416` adds the table `elitea_auth.admin_elicitation_states`. It
is additive.

**Needs your attention.**

- **Nothing changes while *Allow plans* is off**, which is the default.
- **A form is answered by the client.** A dangerous plan that grants no access and
  adds no outside endpoint can be confirmed in a form of a `2026-07-28` client. Enable
  only clients you trust to show it to the person. Every other plan is confirmed or
  applied on a page of Main.
- `access.agent_admin_refused` has the new reason `request_state_invalid`.
