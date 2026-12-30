---
date: 2026-12-30
---
## Spend records, scheduled runs and the price sync are steadier

The ledger that keeps each billed request from being counted twice is now pruned by the scheduler, so it no longer grows without end, and it never drops a record while a late delivery of that request could still arrive. When the scheduler is stopped, it finishes the spend it is writing before it closes, and an alert tells you when the write-back has been detached for more than five minutes. The pass that starts scheduled pipeline runs now stays fair to every project when the platform has no room for a new run: it stops at the first refusal, tries again after a few seconds and starts the next pass after the last project it finished. The price sync reads the public price sheet through a 16 MiB limit, and the sync-tombstone sweep rotates its start. Several lookups behind scheduled runs, webhook limits and native sign-in cleanup are faster. Operators: the upgrade adds three migrations, and some of them build an index while writes to a table wait; see the upgrade notes of 30 December 2026.
