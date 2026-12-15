---
date: 2026-12-15
---
## Project deletion finishes, and a clearer sign-in page

Deleting a project that had used a conversation workspace no longer stalls: the workspace storage is removed with the rest of the project. If a sign-in returns to a different address than it started from (for example `127.0.0.1` instead of `localhost` on the standalone stack), you now see a short page telling you to open the deployment's configured address and sign in again, instead of a bare error.
