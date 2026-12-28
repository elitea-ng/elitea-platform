---
date: 2026-12-12
---
## OAuth2 sign-in for webhook export sinks

**A webhook export sink can authenticate with OAuth2 client credentials.** It gets a bearer token from your identity provider with a client secret, a signed certificate assertion or a workload identity token, refreshes it before it expires, and sends a token request only through the same egress checks as the intake. The secret and the key are sealed (or a mounted file) and never shown. See [OAuth2 client credentials](/console/audit-trail#oauth2-client-credentials).
