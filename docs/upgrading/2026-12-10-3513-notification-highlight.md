# Web: the pushed notification is marked on Settings › Notifications (#3513, ADR-0058 E5.8)

**What changes.** `/settings/notifications?notification=<id>`, the link of a
security web push, marks the row with that id and scrolls to it when the row is
on the page that loads. An id that is not on the page, or a value that is not a
positive integer, changes nothing.

**Who is affected.** People who open the link of a security web push. Nothing
changes in the push payload, the service worker, the database or the contract.

**What to do.** Nothing.
