---
date: 2026-12-10
---
## New personal access tokens are recognizable and stored as a hash

A personal access token you create now starts with `elitea_pat_`. Elitea stores only a one-way hash of its secret, so a copy of the database gives no working token, and secret scanners can find a token that was pasted by mistake. Tokens you already have keep working. See [Personal tokens: Token format](/menus/settings/personal-tokens#token-format).

Browser sessions are stored the same way: the database keeps only a hash of the session cookie. The older signed session cookie is refused, so a browser that still holds one shows the sign-in page once. See [Authentication: How a session is stored](/console/authentication#how-a-session-is-stored).
