---
date: 2026-12-09
---
## Security signals can be triaged

Reviewers who hold `security.signals.review` can now set a signal's state (`acknowledged`, `resolved` or `false_positive`) with a reason code and a short note, and run a response from it: suspend the signal's agent (which also needs `safety.suspend`), record that they opened the person's record, or mark it a false positive. The signal list shows and filters by the state (or by `open`, for new and acknowledged signals), and false positives leave the overview counts. Every review is in the admin audit trail without its note. The triage screen in the admin console follows in a later release. See [Triage](/console/enterprise-controls/security-signals#triage).
