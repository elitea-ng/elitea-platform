---
date: 2026-12-20
---
## The legacy administration access has ended

The sunset of the legacy administration items was brought forward to today. This release is a major version, and it removes three things at once:

- Personal access tokens with `inherit` administration access carry none any more, and identity providers can no longer be repaired with a token. A deployment on single sign-on only needs a sealed break-glass credential of the level `super_admin` **before** it upgrades.
- The broad permissions `runtime.plugins` and `configuration.governance` are replaced in every role by the narrow permissions they stood for.
- A dangerous administration action sent without a reason is refused with `400 reason_required`.

The 90-day notice and the notice to each token owner are waived. Read [The sunset date](/deployment/upgrade-administrative-roles#the-sunset-date) before you upgrade.
