---
date: 2026-12-20
---
## Old-format tokens are refused, and sessions use their own key

**Legacy-format personal access tokens stop working by default.** A token in the older signed format is now refused with `401` and the reason `legacy_pat_format`. Create a new token under **Settings > Personal tokens** and delete the old one. The Access posture item `legacy_format_tokens` counts what is left. Administrators can set `ELITEA_PAT_LEGACY_FORMAT=accept` to allow them for one more release. See [Retiring the legacy format](/console/authentication#retiring-the-legacy-format).

**Sign-in cookies use their own key.** New session cookies are signed with a key derived for that purpose. Cookies you already hold keep working until 2027-03-01.
