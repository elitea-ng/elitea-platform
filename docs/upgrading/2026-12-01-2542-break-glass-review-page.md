# Break-glass: the review page (#2542, ADR-0059 R3.11)

**What changed.** The review after use of a break-glass elevation is done
in the console, at `/admin/app/break-glass/reviews/<id>`. The page shows
the elevation, its recorded reviewers, the changes made under it (flagged
first; after a sealed sign-in, the identity trust repairs first of all),
and the grants the holder gave, and records the outcome through the
existing `POST /api/v2/admin/access/elevations/{id}/review`. The
Break-glass page lists the reviews that wait for the caller, every
elevation with its state, and, for a holder of `access.breakglass.manage`,
the revert list with **Mark handled**.

`GET /api/v2/admin/access/elevations` takes a new query parameter,
`awaiting_review=true`: the pending reviews of which the caller is a
recorded reviewer. Any other value than `true` or `false` answers
`400 elevation_request_invalid`. Without it, the route answers as before.

There is no migration and no setting.

**Who is affected.** Holders of `access.breakglass.review` (the Security
auditor role by default) and of `access.breakglass.manage`.

**What to do.** Nothing is required. Tell the reviewers where the
reviews that wait for them are: **Security › Break-glass**, and the
reviews card on Home. See
[Break-glass access](../../apps/elitea-docs/src/content/docs/admin/break-glass.mdx#the-review-page).
