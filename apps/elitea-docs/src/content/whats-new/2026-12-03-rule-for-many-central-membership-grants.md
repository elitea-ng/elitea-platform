---
date: 2026-12-03
---
## A detection rule for many membership grants by one person

A project administrator can add a second account to a project. The platform detects this and does not prevent it. A new default detection rule, `derived.admin_membership_spread` (`high`, taxonomy version 1.3.0), raises one signal when one person writes central memberships into more than 5 projects they are not a member of within 24 hours, or gives one account memberships in more than 5 projects. The signal lists the grants behind it. When one account received them, the signal names that account by its surrogate. The membership signal itself now names the account that received the membership, by surrogate. The threshold and window can be tuned, and the rule cannot be deleted. Signals are stored once the deployment key of a later release is in place. See [Detection rules](/console/enterprise-controls/audit-evidence-and-retention#rules).
