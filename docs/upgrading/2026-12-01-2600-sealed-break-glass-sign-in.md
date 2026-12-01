# Sealed break-glass sign-in: a new public page (#2600, ADR-0059 R2.7b)

**What changed.**

- `elitea-main` serves a new public route, `GET`/`POST /auth/break-glass`,
  outside the authentication middleware: the sealed break-glass sign-in page.
  It is a server-rendered HTML form with no script (`Content-Security-Policy:
  default-src 'none'; script-src 'none'; …`). A person signs in with a sealed
  credential issued by `elitea-main break-glass issue` (#2520) and gets a
  sealed session holding an elevation at the credential's level, for the
  `break_glass` section's sealed default duration (60 minutes unless changed).
- The page is mounted only on a deployment with a single sign-on plane (OIDC
  or SAML, which composes server-side browser sessions) and with every
  control of an elevation composed. Main logs
  `break-glass: the sealed sign-in page is composed` when it is there.
- **Optional source range.** A new environment variable of the Main
  workload, `ELITEA_BREAK_GLASS_SEALED_SOURCE_CIDRS` (comma-separated CIDRs),
  limits the page to those client addresses. It is empty by default, which
  admits every address. An invalid entry stops Main at startup. The chart key
  that fills it (`main.breakGlass.sealedSourceCidrs`) and its render guard
  come in a later release (#2601); until then set the variable through the
  Main workload's extra environment.
- The client address is resolved through the same trusted proxy list as the
  other sign-in limiters (`ELITEA_TRUSTED_PROXY_CIDRS`, from
  `global.trustedProxyCidrs`, plus the Form document's
  `trusted_proxy_cidrs`). **Set it** if Main is behind an ingress: without it
  every request has the ingress's address, the range admits or refuses
  everyone, and the per-client attempt limit (10 per 15 minutes) is one
  shared bucket, so the page can be locked out.
- **HTTPS is required.** The sealed session cookie is
  `__Host-elitea_sealed` (`Secure`, `Path=/`), which a browser refuses over
  plain HTTP; on a deployment without TLS the page cannot sign anyone in.
- New security audit events: `admin.elevation` `credential_used` on each
  use, and a `decision` event `admin.elevation.sealed_signin_refused` for a
  refused attempt the limit admitted. A SIEM mapping may need the new action.
- A stored identity provider whose row does not decode no longer stops Main
  at startup: Main logs `the stored identity provider is unreadable`, mounts
  the sign-in plane in a degraded state and keeps serving. With credential
  governance on, a repaired stored provider marked for Entra is refused until
  the next restart.
- An environment OIDC provider (`OIDC_ISSUER_URL`) that cannot be discovered
  at startup no longer stops Main: the failure is logged and discovery is
  retried on the next sign-in. An OIDC configuration in the environment that
  does not parse (`load OIDC configuration`) still stops it.
- Signing out through `/auth/logout` (and the OIDC and SAML logout routes)
  also ends the browser's sealed session and its elevation.

**No migration.** The page uses the tables of #2520, #2521 and #2519.

**Who is affected.** Operators of a single sign-on deployment: decide whether
to set a source range, check the trusted proxy list, and allow
`/auth/break-glass` through any edge rule that restricts `/auth/*` paths. See
the [break-glass runbook](../../apps/elitea-docs/src/content/docs/deployment/break-glass-runbook.mdx#sign-in-with-a-sealed-credential).

**Rollback.** The previous release has no page; a credential issued or used
stays as it is. An unreadable stored identity provider row stops the previous
release at startup again.
