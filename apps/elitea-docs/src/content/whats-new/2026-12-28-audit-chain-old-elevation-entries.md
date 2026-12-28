---
date: 2026-12-28
---
## The check of the audit chain reads elevation entries written before 9.0

On an installation upgraded from 8.x, the scheduled check of the security audit chain could report a break at an elevation entry written before the upgrade, although the entry was unchanged. The check now reads those entries as they were written. The false break and its repeated critical signal end with the next pass; nothing needs to be done, and the signals already recorded stay as history.

A break that lasts is now notified once, with a reminder at most every 24 hours, instead of twice an hour. A different break, or one that comes back after the chain verified, is notified at once.
