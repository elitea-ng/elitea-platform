# Break-glass and Access history: SAML renews the requesting session, reviewer-only queue, access review exports in the history (#3178, #3188, #3191, ADR-0059)

**What changed.**

- **SAML re-authentication renews the session that asked (#3178).** A
  limited SAML sign-in (`/auth/saml/login?max_age=…`, `ForceAuthn`) started
  from a live browser session now renews that session in place, as the OIDC
  and Form sign-ins do. The session keeps its reference and its expiry, its
  cookie value is replaced, and `admin.access.session_reauthenticated` is
  written. To get there, the ACS answers the identity provider's cross-site
  POST of such a sign-in with a short HTML page. The page sends the same
  `SAMLResponse` and `RelayState` back to `/auth/saml/acs` from Elitea's own
  origin, and the browser includes the session cookie with that request. The
  assertion is verified and the login consumed once, on the second POST. The
  page appears at most once per sign-in and has a **Continue** button for a
  browser that runs no script. Every other SAML sign-in is unchanged. The
  workaround in the #2597 note (sign in again first, then request, approve
  and start within the window) is no longer needed.
- **The review queue opens on `access.breakglass.review` (#3191).**
  `GET /api/v2/admin/access/elevations?awaiting_review=true` (the caller's
  own review queue: only the elevations the caller is a recorded reviewer of,
  with their reason text) now admits a holder of `access.breakglass.review`
  without `access.roles.view`, `admin.auth.users` or `modes.users`. The plain
  list (without `awaiting_review=true`) still needs one of those three and
  answers `403` otherwise. The console shows the queue on the Break-glass page
  and on Home on the review permission alone.
- **Access review exports in the Access history (#3188).**
  `GET /api/v2/admin/access/history` has a fourth kind,
  `access_review_export`: one entry per run of the access review export, read
  from the audit row the export already writes, with the actor, the time, the
  format, the sets with their row counts and the period. `kind` accepts the
  new value. Shared migration `0366_access_history_access_review_index.sql`
  adds the partial index `audit_events_access_review_recent` on
  `centry.audit_events (timestamp DESC, id DESC) WHERE entity_type =
  'access_review'`.

**Who is affected.**

- SAML deployments that use break-glass: the start after a SAML re-sign-in
  now succeeds in the session that made the request.
- Deployments with a custom role that holds `access.breakglass.review`
  without a list permission: its holders now read their own review queue.
  The built-in roles are not affected (the Security auditor already held
  both).
- Any client of `GET /api/v2/admin/access/history` that switches on `kind`:
  handle (or skip) `access_review_export`.
- Operators with a very large audit trail: migration 0366 builds an index
  over `centry.audit_events` and holds back audit writes while it runs.

**What to do.**

- If the web edge, a WAF or a proxy rewrites or blocks HTML answers from
  `/auth/saml/acs`, allow a `200 text/html` answer there. The page carries its
  own `Content-Security-Policy` (script allowed by hash, form posts to this
  origin only).
- On a very large trail, create the index before the upgrade, outside a
  transaction:
  `CREATE INDEX CONCURRENTLY IF NOT EXISTS audit_events_access_review_recent
  ON centry.audit_events (timestamp DESC, id DESC) WHERE entity_type =
  'access_review';`. The migration then finds it.
- Review custom roles that hold `access.breakglass.review`: their holders now
  see their review queue and the reason text of the elevations in it.
