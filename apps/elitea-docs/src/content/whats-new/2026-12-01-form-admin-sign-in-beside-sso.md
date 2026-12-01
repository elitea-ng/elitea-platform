---
date: 2026-12-01
---
## Form sign-ins by administrators beside single sign-on are recorded

Where Form sign-in is on beside an identity provider, the Form password of an administrator is a local way in with no reason, no expiry and no review. It keeps working, so that nobody is locked out, and now:

- Each Form sign-in of a person who holds an administration role is recorded in the security audit, with the person and the session.
- A new break-glass setting, **Refuse Form administration**, removes the administration permissions of Form sessions while an identity provider is enabled. People still sign in with Form and keep their project access. It is off by default.
- The access posture list recommends the setting once a sealed break-glass credential exists.

A deployment with Form sign-in only is not affected. See [Form sign-in beside single sign-on](/admin/break-glass#form-sign-in-beside-single-sign-on).
