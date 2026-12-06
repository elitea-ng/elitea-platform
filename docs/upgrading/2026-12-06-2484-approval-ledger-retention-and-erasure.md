# Approval ledger follows its run, its project and the people in it (#2484, ADR-0058 E11.4)

**What changes.**

- The approval ledger (`elitea_runtime.approval_ledger`) stays append-only.
  Shared migration `0315` lets its trigger admit exactly three writes, each one
  only from the path that names it:
  - the `step_record` retention deletes a run's ledger rows together with the
    run, after the run's own age, legal hold and export checks. A run whose
    steps were never recorded keeps its rows;
  - a project deletion deletes the project's ledger rows in its decision
    transaction, except the rows a legal hold covers (a project, user or agent
    hold). The kept rows are deleted by the retention sweep once no active
    hold covers them;
  - an account deletion replaces the deleted person on their rows with
    `actor_kind = 'erased'` and no user id. The row stays: approval and
    rejection counts (the agent scorecard, the unattended-run views) still
    count it. An active `user` legal hold on the person defers this until
    the hold is released; the retention sweep then erases them.
- Every other update or delete of a ledger row is refused, as before.
- An index on `actor_user_id` keeps the account delete fast.

**Who is affected.** Installs that use approvals. The migration re-creates
three checks on the ledger, which validates every row under an
`ACCESS EXCLUSIVE` lock: approval pauses and decisions wait for it. On a
large ledger (millions of approval events) it takes noticeably longer. Ledger rows no longer
outlive their run's `step_record` retention or their project. A deleted
person's decisions show no person.

**What to do.** On a large ledger, run the upgrade in a quiet period. A legal hold placed before a project is deleted keeps
that project's approval history until the hold is released. A report that
joins the ledger to accounts on `actor_user_id` should expect `erased` rows
with no user id.
