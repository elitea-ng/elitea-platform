---
date: 2026-12-10
---
## Older personal tokens are marked "Legacy format"

On the Personal Tokens page, a token created before the `elitea_pat_` format now shows a **Legacy format** badge, and none of its value is shown. It still works, but a later release refuses it by default: create a new token, move your scripts to it, and delete the old one. See [Personal tokens: Token format](/menus/settings/personal-tokens#token-format).

Administrators can retire the older format with `ELITEA_PAT_LEGACY_FORMAT`. See [Authentication: Retiring the legacy format](/console/authentication#retiring-the-legacy-format).
