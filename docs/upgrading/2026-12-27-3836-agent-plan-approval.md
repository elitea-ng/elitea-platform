# Approval of a critical plan for its client (#3836, ADR-0064)

**What changed.** The page of a critical plan that a client made has a new section, **Approval for the client**, shown only where *Apply critical plans from a client* is on. It uses the fresh sign-in of 2026-12-26 (#3835). It adds two browser routes under `/api/v2/console/plans/{planID}/`: `approval` and `approval/complete`. Both are refused to a token and under a break-glass elevation.

**Migrations.** One, additive: shared 0446 creates the table `elitea_auth.plan_approvals`. A row lives for minutes and is kept 90 days after its use, for the audit trail. The routine `main.agent_plan_housekeeping` (Schedules page) removes it, and deleting a user removes theirs. Nothing is needed from you.

**What to do.** Nothing, unless you turn *Apply critical plans from a client* on: your identity provider must then honour forced re-authentication, as described in the note of #3835. Upgrade every elitea-main replica before you rely on the approval.
