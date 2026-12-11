# Database and chart: audit tables append-only for the app role, two-role E2E stacks, Secret files 0440 (#3486, #3488, #3463)

**What changed.**

- **Audit tables (#3486).** Shared migration 0381 takes `UPDATE`, `DELETE` and
  `TRUNCATE` on `centry.audit_events`, and every write on the audit chain
  tables, from the app role. The app role can still insert and read audit
  rows. Three paths change audit rows, and each runs through a function that
  the owner owns (`SECURITY DEFINER`, fixed `search_path`):
  - the chain link of each new row;
  - the retention sweep (`elitea_runtime.audit_events_retention_batch`), which
    refuses a cutoff inside the last 7 days;
  - the erasure of a deleted person's email.

  `elitea_runtime.grant_app_role` now applies these rules after the DML grant,
  so a later migration run does not give the rights back.
- **Stacks (#3488).** The E2E stack and the full standalone stack
  (`deploy/scripts/standalone-stack.sh`) run with two roles by default, on
  compose and natively. elitea-main and the scheduler connect as
  `elitea_app`. The overlay `deploy/docker-compose.database-roles.yml` is
  removed: its content is now the default. `deploy/docker-compose.yml` stays
  single-role.
- **Chart (#3463).** The chart sets `main.podSecurityContext.fsGroup: 65532`
  for elitea-main and its migrate Jobs. Every Secret file of the main pod,
  the vault key ring included, mounts `0440`, not `0444`
  (`main.secretDefaultMode` and the other `defaultMode` values of the main
  pod).

**Who is affected.**

- Installs with an owner role and an app role (`postgresql.ownerExistingSecret`):
  - Upgrade elitea-scheduler with elitea-main. A scheduler of the previous
    release gets "permission denied" on its retention delete after 0381.
    Each pass then logs ONE line at error level,
    `auditretention: sweep pass failed`, and records the outcome `error` for
    the routine. It does not retry before the next pass (hourly by default)
    and it does not exit, so it does not crash-loop. No chart alert reads
    this outcome. It deletes nothing until the new scheduler runs, so
    nothing is lost. If your own log alerts fire on error lines, silence
    that line for the upgrade window. The new scheduler sweeps through
    `elitea_runtime.audit_events_retention_batch`. If its database still
    refuses a privilege, it logs one warning per pass with an upgrade hint,
    not an error.
  - A script or a tool that deletes or changes audit rows as the app role is
    refused. Run it as the owner, or use the retention policy.
- A single-role install gets the functions and no revoke. Nothing changes for
  it.
- Charts on a cluster whose admission policy assigns or forbids `fsGroup` (for
  example OpenShift SCCs, or a Pod Security admission rule of your own).
- Operators who mount extra Secret files into the elitea-main pod.
- Local users of `OVERLAY=deploy/docker-compose.database-roles.yml`. Remove
  the setting. A stack volume created before this change has no `elitea_app`
  role in the E2E stack; run `e2e-stack.sh down` (it drops the volume) and
  `up` again. The full standalone stack creates the role in `db-init` on the
  next `up`.

**What to do.**

1. Roll out elitea-main (its migrate Job applies 0381) and elitea-scheduler in
   the same upgrade.
2. If your admission policy assigns the group, set
   `main.podSecurityContext.fsGroup` to that value. If it forbids an
   `fsGroup`, set `main.podSecurityContext.fsGroup: null`, set
   `main.secretDefaultMode` and each `defaultMode` of the main pod to `0444`,
   and keep the modes you had. The chart refuses a mode that the pod cannot
   read, and names the value.
3. Give a Secret that you mount into the elitea-main pod yourself the mode
   `0440` (with the fsGroup) or `0444`. Without a read bit for the pod's
   group or for others, elitea-main stops at start-up with "permission
   denied".
