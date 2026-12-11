---
date: 2026-12-10
---
## Each signing purpose can have its own key

Administrators can now give session cookies, run tokens, vector tokens, pre-publish validation tokens and the sign-in limiter each their own key, and rotate one without touching the others. Values signed before a rotation keep working for the overlap window you choose. Without any change, every key is derived from `APPLICATION_SECRET_KEY` as before. See [Configuration: Per-purpose signing keys](/deployment/configuration#per-purpose-signing-keys).
