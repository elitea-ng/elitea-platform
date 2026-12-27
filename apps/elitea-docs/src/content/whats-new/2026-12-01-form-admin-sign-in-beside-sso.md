---
date: 2026-12-01
---
## Form sign-ins by administrators beside single sign-on are recorded

Where Form sign-in is enabled and an identity provider is configured, the Form password of an administrator gives administration with no reason, no expiry and no review. It keeps working, so that nobody is locked out, and now:

- Each Form sign-in of a person who holds an administration role is recorded in the security audit, with the person and the session.
- A new break-glass setting, **Refuse Form administration**, removes the administration permissions of Form sessions while single sign-on serves sign-ins. People keep their project access. It is off by default, and switching it off needs a standing `super_admin`.
- The access posture list recommends the setting once a sealed break-glass credential of the level `super_admin` exists.

Main selects the sign-in plane when it starts: with single sign-on started, the Form sign-in page is not served, and the setting applies to Form sessions issued before that restart. A deployment with Form sign-in only is not affected. See [Form sign-in beside single sign-on](/console/break-glass#form-sign-in-beside-single-sign-on).
