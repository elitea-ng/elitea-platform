# Blocked notice: clients read the failure frame and the suspension refusal (#3504, #3510, ADR-0058 E6)

**What changed.**

- Client contract 1.123. `ChatExecutionError`, the refusal body of a chat
  send, continue and regenerate, now declares the optional members that the
  409 `execution_suspended` body has carried since #2681: `code`, `scope`,
  `scope_key`, `suspension_id` and `blocked_notice` (`BlockedNotice`, kind
  `suspended` and `reported`). The server's answer is unchanged. Only the
  contract and the generated clients (Go, web, mobile) changed.
- The web chat and the mobile app read `response_metadata.blocked_notice`
  from the `execution.failed` event with the shared client parser, with
  `reported` as sent, and show it as the failure's notice. A frame without a
  notice still gets the notice that its failure code means.
- The web chat and the mobile app show the `blocked_notice` of a refused
  start's 409 body ("This agent is suspended.") in place of the body's
  `error` text. On the web, a regenerate that a suspension refused keeps
  the previous answer and no longer falls back to the older regenerate
  route. Approval, sign-in and pipeline continuations show the same
  notice. On mobile, a queued message that a suspension refuses is marked
  "Not sent: This agent is suspended.".
- The worker's tool-level notices (`tool_denied`, `approval_rejected`,
  `egress_refused`) and the `suspended` notice for a run in flight that a
  suspension cancels shipped with #2681. This change adds no worker or
  database change.

**Who is affected.** An API client generated from `v2.yaml` gets the new
optional members of `ChatExecutionError`. A client before 1.123 ignores
them.

**What to do.** Nothing. There is no migration and no configuration change.
