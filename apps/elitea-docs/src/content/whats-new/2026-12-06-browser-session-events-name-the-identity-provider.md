---
date: 2026-12-06
---
## The Audit Trail lists browser sign-in, sign-out and session end, with the identity provider

The Audit Trail lists browser sign-ins, sign-outs, revoked sessions and expired sessions on its default view, as `session.start`, `session.logout`, `session.revoke` and `session.expire`. Each row names the person and the sign-in method. For a single sign-on through a provider configured under **Authentication**, it also names that provider, for example `provider=oidc idp=corporate_sso`. Rows never hold a cookie, a token or a query string. Form sign-ins are not listed yet. See [Browser sign-in and session end](/console/audit-trail#browser-sign-in-and-session-end).
