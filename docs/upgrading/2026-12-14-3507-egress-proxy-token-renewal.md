# Worker egress proxy token renewal (#3507)

**What changes.**

- In `worker.networkPolicy.mode: proxy`, elitea-main re-issues the worker's
  egress proxy run token on lease renewal. Before, the token lived until the
  command's deadline (at most 24 hours), and a run that outlived it was
  refused public requests with `egress_proxy_expired`.
- A token is re-issued when the token the worker holds expires within three
  leases (at least one minute). A re-issued token lives
  `egressProxy.defaultTurnWall` (default one hour), never less
  than the lease and never more than 24 hours. The first token of a claim is
  unchanged: it lives until the command's deadline.
- The new token is built from the claim's own signed command, read back and
  verified: the same run, project and egress policy as the first token. A
  run that is cancelled, draining, suspended, settled or no longer claimed
  gets no new token. A token already issued is not revoked: it stays valid
  until it expires (at most `egressProxy.defaultTurnWall`, or the lease if
  longer, after its last renewal), for the run's own policy only. The first token behaves the same
  way, up to the command's deadline. Keep `egressProxy.defaultTurnWall`
  short if that window matters.
- Contract, additive only: `RenewLeaseRequestV1.egress_proxy_expires_at_unix_millis`
  (field 16), `RenewLeaseResponseV1.egress_proxy` (field 16), and the server
  capability `runtime.worker_egress_proxy_renewal.v1` on the claim receipt.
  A worker sends field 16 only when the receipt carries that capability, so
  an older Main never sees it.

No migration. No new setting. No stored data changes.

**Who is affected.** Only installs with `worker.networkPolicy.mode: proxy`
(where `ELITEA_WORKER_EGRESS_PROXY` is `true`). Mode `public` is unchanged.

**What to do.** Nothing. Upgrade elitea-main and the worker in any order:

- a new worker with an older Main never asks for a new token, and behaves
  as before;
- a new Main with an older worker never sends one.

Runs claimed before the upgrade keep their first token; runs claimed after
both are upgraded get re-issued tokens. To make re-issued tokens shorter or
longer, set `egressProxy.defaultTurnWall` (`ELITEA_EGRESS_PROXY_DEFAULT_TURN_WALL`
on elitea-main). It also sets the lifetime of cloud-turn run tokens.
