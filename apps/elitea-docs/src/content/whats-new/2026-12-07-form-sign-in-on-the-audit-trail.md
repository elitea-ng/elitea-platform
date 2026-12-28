---
date: 2026-12-07
---
## Form sign-in, sign-out and expiry on the Audit Trail

A Form sign-in (user name and password) is now recorded on the Audit Trail like a single sign-on: a `session.start` row when the person signs in, `session.logout` when they sign out, `session.revoke` when a deactivation or SCIM deprovisioning ends the session, and `session.expire` (`reason=absolute`) when the session reaches the end of its lifetime. Each row names the person and shows `provider=form`, reaches your SIEM with the other audit events, and never holds the session cookie. Entering the password again at the password prompt is the same session and writes no new row. See [Browser sign-in and session end](/console/audit-trail#browser-sign-in-and-session-end).
