# Platform settings: a deleted account is no longer named as the last editor of any section (#3436, ADR-0058)

**What changed.**

- Deleting a user account now clears the person as the author (`updated_by`)
  of every key they saved in every section of `centry.platform_config`, not
  only the **Security Signals** section (#3346). The author is matched by the
  account's e-mail (case-blind), its decimal id, or `user:<id>`. An e-mail a
  living account still holds is not matched, and an author Elitea wrote
  itself (`elitea-main`, `helm-seed`, `connector-request:<id>`, ...) stays.
- The values are not touched, and each change stays in the security audit
  trail. It runs in the account delete's transaction, hold or not.
- No migration: every section stores its author in the same column.

**Who is affected.** Nobody needs to act. Rows written before the upgrade by
people whose account was deleted earlier keep their author until the key is
saved again; to clear them now, a database administrator can set
`updated_by` to NULL on rows whose author no longer has an account.

**What to do.** Nothing.
