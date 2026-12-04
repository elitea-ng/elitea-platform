# Break-glass: the banner of an elevated session and End now (#2617, ADR-0059 R3.10b)

**What changed.** Every console page of an elevated browser session shows
a banner with the level of the elevation, the time left and **End now**.
The time left counts down from the expiry in the capability document
against the server's time in the same document (`server_time`). Under five
minutes left, the banner warns. At the expiry, it says that the elevation
ended and the console reads the capability document again, so each page
turns read-only or closes without a reload. **End now** ends the elevation
(`POST /api/v2/admin/access/elevations/{id}/end`, end reason `holder`) and
the banner goes.

There is no migration and no setting.

**Who is affected.** Every person who starts an elevation in the console.
Another session of the same person shows no banner: the elevation is bound
to the session that started it.

**What to do.** Nothing is required. Tell the people who may use
break-glass to end an elevation with **End now** when the work is done,
rather than leave it to run out. See
[Break-glass access](../../apps/elitea-docs/src/content/docs/admin/break-glass.mdx#the-banner-of-an-elevated-session).
