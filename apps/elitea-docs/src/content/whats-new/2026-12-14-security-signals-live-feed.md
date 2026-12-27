---
date: 2026-12-14
---
## Security signals: live list, and lag and backlog per sink

**New signals show up while you look.** The **Signals** tab of **Security › Security signals** shows **New signals: N** when signals you may read arrive; **Show** puts them at the top of the list. Each viewer gets only the signals of the projects they may see. The list also refreshes after a reconnect, and every two minutes when the live stream is unavailable. A project's own security view is unchanged: it reads only its project's routes. See [Signals](/console/enterprise-controls/security-signals#signals).

**See how far behind each SIEM is.** The **Export** tab shows each sink's **Lag** (the age of the oldest event it has not received) and **Backlog** (how many wait), beside **Last delivered**. See [Export](/console/enterprise-controls/security-signals#export).
