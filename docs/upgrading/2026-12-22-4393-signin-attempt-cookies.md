# Sign-in cookies are kept per attempt

What changed: the OIDC sign-in cookies `oidc_state`, `oidc_nonce` and `oidc_pkce` now carry a suffix that names the attempt (for example `oidc_state_1a2b3c4d5e6f7a8b`). Sign-ins started in parallel in one browser no longer replace each other's cookies, and a repeated callback of a sign-in that already completed lands on its target instead of the page "Sign-in could not continue". The flags, the five-minute lifetime and the checks of the state, the nonce and the PKCE verifier are unchanged.

Who is affected: people who start a sign-in at the moment of the upgrade (the sign-in finishes with the old cookie names only on the old version, so it has to be started again), and edge or proxy rules that match the three cookie names exactly.

What to do: if a rule matches `oidc_state`, `oidc_nonce` or `oidc_pkce` by exact name, match the prefix. If the page "Sign-in could not continue" still appears, follow the checklist under "Sign-in could not continue at the callback" in the deployment configuration guide: the address people open must equal the host of `OIDC_REDIRECT_URI` (`global.publicUrl`), and the edge must forward `X-Forwarded-Proto: https`.
