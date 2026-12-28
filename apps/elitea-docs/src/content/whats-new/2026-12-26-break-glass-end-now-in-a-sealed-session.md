---
date: 2026-12-26
---
## End now works in a break-glass session

In a break-glass session opened at `/auth/break-glass`, the **End now** button of the console banner now ends the session. It ends the elevation the session runs on, signs you out and shows a notice with a link to the break-glass sign-in. Before, the button was refused in that session and nothing on screen said so.

- A break-glass session can end only its own elevation. Every other elevation route still refuses it, and the console no longer offers it the break-glass controls it cannot use.
- When **End now** fails in any session, the reason now stays under the text of the banner until you try again.

See [break-glass sessions](/console/break-glass#sealed-sessions).
