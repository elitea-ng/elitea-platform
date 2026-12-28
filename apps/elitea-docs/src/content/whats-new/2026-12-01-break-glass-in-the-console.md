---
date: 2026-12-01
---
## Ask for, approve and start break-glass in the console

The admin console has a **Break-glass** page under Security. When you need administration access that your roles do not give, ask for a short elevation there, and a second person approves it.

- The request names a reason, an optional ticket and a duration up to the limit of the deployment. There is no extension.
- Approvers get an e-mail that links to the request. The page fits a phone, and it shows the level the approval gives before you confirm.
- Nobody approves their own request.
- Start the approved elevation in the same browser. If your sign-in is too old, the console sends you to sign in again and back. On SAML, the page tells you what to do instead.
- While the elevation runs, a banner on every console page shows the level and the time left, with **End now**. When it ends, the pages show what your own roles allow, without a reload.

See [Break-glass access](/console/break-glass#in-the-console).
