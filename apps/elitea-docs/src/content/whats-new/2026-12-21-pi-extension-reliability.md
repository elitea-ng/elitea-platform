---
date: 2026-12-21
order: 3
---

## Pi: reliable answers and clearer sign-in errors

Asking an agent from Pi no longer loses your answer when it takes longer than the wait: you get the part that arrived, the position it reached and a tool to continue from there. Sign-in now gives up after five minutes and says exactly what an admin must register when the deployment does not know the Pi client, and a sign-in that cannot be refreshed tells you whether to sign in again, update the extension or simply retry. Requests have timeouts, reads are retried, an `apiKey` written as `$VARIABLE` or `!command` in `models.json` is honoured, and the discovery tool works.
