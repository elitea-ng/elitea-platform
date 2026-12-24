---
date: 2026-12-23
---

## An Inventory graph can follow its branch

A source that has the new switch on is now refreshed when its branch moves: the platform checks GitHub, outbound only, and starts one incremental ingestion with the access of the person who switched it on, at most one at a time and no more often than the minimum interval. If a different person changes what the source reads, or the source toolkit reads from somewhere else, the refresh stops until a person confirms it. The row shows when it last checked, and says so when the job has not checked for a while. A source never ingested is not started for you, and a run above the size threshold is shown on the row, not forced. Every source is still off.
