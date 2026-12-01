---
date: 2026-12-01
---
## Critical admin actions ask for a recent sign-in

A critical administration action now needs a sign-in from the last 15 minutes, not only a browser that is still signed in. Critical actions include giving an administration role, editing the permission matrix, changing identity trust, shortening a retention policy and deleting a project from the admin console. A browser left signed in, or a stolen session, can no longer make these changes without the person signing in again.

- If your sign-in is older, the console sends you through your sign-in and back to the same page. **Finish the action** then sends what you had confirmed, with the same reason.
- The limit is the deployment's existing re-authentication setting (`ELITEA_SESSION_REAUTHENTICATION_MAX_AGE`, 15 minutes by default).
- Personal access tokens were already refused on critical actions, and nothing changes for them.
