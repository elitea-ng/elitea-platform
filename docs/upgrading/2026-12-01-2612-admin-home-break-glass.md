# Admin Home: break-glass requests and queues (#2612, ADR-0059 R3.3b)

**What changed.** The admin console's Home shows the break-glass state of
the person who opens it: the elevation of this browser session, the
person's own request in each state (waiting, denied, expired, approved and
not started) with a link to make one, and three queue cards: requests to
approve, reviews waiting for the person, and open revert entries. Each
queue shows only to a holder of the permission that acts on it.

A person whose roles open nothing in the console but Break-glass (the
**Emergency access** role) now lands on Home, which is the request form
with a link to the sealed sign-in of the runbook, instead of being sent to
the Break-glass page.

There is no migration, no setting and no new route.

**Who is affected.** Everyone who uses the admin console; most of all the
holders of the Emergency access role.

**What to do.** Nothing is required. See
[Break-glass access](../../apps/elitea-docs/src/content/docs/admin/break-glass.mdx#on-home).
