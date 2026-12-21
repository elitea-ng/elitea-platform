# Administration: `inherit` on tokens has ended; token-based identity repair has ended (#2548, ADR-0059 R4.2)

**BREAKING CHANGE, major release.** The sunset removal of ADR-0059 (`inherit` tokens, the legacy permission names and the missing-reason warning period) ships in one pull request and one major release. The owner brought the sunset date forward to the day it merged, **2026-12-20** (`SunsetAfter` in `services/elitea-main/internal/adminaccess/registry.go`), so the 90-day notice and the 30-day per-owner notice for `inherit` tokens are **waived** (ADR-0059 amendment 2026-12-20; `NoticeWaivedBy` in the same file). No notice period is left: every deployment that upgrades is affected on its first start.

**What changed.**

- A personal access token with administration access `inherit` carries no administration access any more. A shared migration (0396) turns every `inherit` token to `none`; a token that still reads `inherit` (a replica that has not been upgraded yet) is read as `none`. Creating a token, or changing the scopes of one, with access `inherit` answers 400.
- The inherit notice job is gone: the token expiry sweep sends no `inherit` notice, and the token responses no longer carry `inherit_ends_on`.
- Token-based repair of an identity provider has ended. The identity trust actions say `token: never` in the action table: no token calls them, whatever its access.

**Who is affected.** Every deployment with an `inherit` token. A deployment whose only sign-in plane is single sign-on is affected most: if the identity provider is wrong, the token that used to repair it is gone.

**What to do BEFORE upgrading.**

1. Issue a sealed break-glass credential of the level `super_admin` (see the [break-glass runbook](https://github.com/elitea-ng/elitea-platform/blob/main/apps/elitea-docs/src/content/docs/deployment/break-glass-runbook.mdx)). Without one, a deployment on single sign-on only has no way back in when the identity provider fails. The posture check `no_emergency_path` fails, and Main logs the failing check at start (it still boots, so you can issue the credential after the upgrade, but then you have none during the upgrade).
2. List the `inherit` tokens (the **Tokens** tab of Access) and replace each with a token that has `scoped` access and only the permissions its automation needs. Automation that used an `inherit` token for a critical action cannot use a token at all: critical actions need a browser session after a recent sign-in.
3. Read the **Posture** tab of Access first after the upgrade: `no_emergency_path` and the `inherit` token count must pass.

**Rollback.** The previous release still has `inherit`. The migration does not restore it: tokens that were `inherit` stay `none` and must be re-issued with scopes.
