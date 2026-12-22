# Admin console: one Break-glass home, one Credentials item, one Audit item (#4200)

Issue: #4200, story D of the admin console redesign (#4196). Client and navigation only: no API, route or permission changes.

What changed:

- **Break-glass** has one home, **Security › Break-glass**. The reserved account, the sealed credentials and the policy (the durations, caps, review times and the approval switch) are on that page, for a holder of `access.breakglass.manage`. **Access** loses its **Break-glass account** tab and shows a card that links to the page. The **Break-glass** section of **Configuration** keeps its row, and the row opens the page; it no longer has a second form.
- **Credential inventory** and **Permission trimming** are two tabs of one **Credentials** item in **Agents and governance**.
- **Audit Trail** and **Access history** are two tabs of one **Audit** item in **Security**.

Who is affected: administrators who bookmarked or documented a page; nothing else. Every old address still opens the same page: `/admin/app/credential-inventory`, `/admin/app/permission-trimming`, `/admin/app/audit`, `/admin/app/security/access-history`, `/admin/app/security/break-glass`. `/admin/app/access?tab=break-glass` opens the Break-glass page for a holder of `access.breakglass.manage`, and the first tab of Access for anyone else.

Permissions are unchanged. The console document still lists the same items, so each tab keeps its own gate: a role that opens only one tab of Credentials or Audit sees that tab alone, the item opens at the first tab it can read, and a typed address of a tab it cannot read shows the access-denied page for that tab. The sealed credential list is still read once per opening of the Break-glass page, and each read is still a security audit event.

What to do: nothing. If a runbook or an end-to-end test of yours names the **Break-glass account** tab or the nav links **Permission trimming** and **Access history**, point it at the pages above. The test ids `admin-credentials-tab-<inventory|trimming>` and `admin-audit-tab-<trail|history>` name the new tabs.
