---
date: 2026-12-01
---
## Access history: who changed who can do what

**Security › Access history** lists three things, newest first:

- every administration role assigned or removed;
- every break-glass elevation;
- every write into a project with a central permission, by a person who is not its member.

Filter by person, kind and period. An elevation shows its state, times and reason code. Only a break-glass reviewer, signed in through the browser, sees its reason text. The API `GET /api/v2/admin/access/history` answers the same three kinds.

See [Access history](/console/audit-trail#access-history).
