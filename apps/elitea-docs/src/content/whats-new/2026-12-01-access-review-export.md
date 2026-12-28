---
date: 2026-12-01
---
## Export an access review for a period

The **Administrators** tab of Access can now download an access review: who holds each administration role and since when, the role changes and the break-glass elevations of a period, and the personal access tokens with administration access. Save every set as one JSON file, or one set as a CSV file for a spreadsheet.

- The built-in `security_auditor` role can export it. So can a holder of `access.roles.view` or `entitlements.export`.
- Elevations show the reason code, the ticket and the review outcome. The reason text, review notes and token values are never in the file.
- Every export is recorded in the audit trail with its period, its sets and the row count of each.

See [Export an access review](/console/users-and-roles#export-an-access-review).
