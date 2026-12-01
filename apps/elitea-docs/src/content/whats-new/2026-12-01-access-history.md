---
date: 2026-12-01
---
## Access history: who changed who can do what

**Security › Access history** lists, newest first, every administration role assigned or removed, every break-glass elevation, and every write into a project made with a central permission by a person who is not its member.

- Filter by person, by kind and by period. Select a name to see only that person's entries.
- An elevation shows its state, times and reason code. Its reason text is shown only to a break-glass reviewer signed in through the browser.
- The history API, `GET /api/v2/admin/access/history`, answers the same three kinds, marked with `kind`.

See [Access history](/admin/audit-trail#access-history).
