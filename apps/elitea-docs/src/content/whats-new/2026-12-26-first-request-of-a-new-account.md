---
date: 2026-12-26
---
## The first request of a new account no longer fails

The first model request of a new account used to be refused once, with the error `project_not_resolved` ("could not resolve project for caller"), because the account's personal project was still being created. A run that started right after the account was made, for example the first run of a webhook, failed with the same cause. The request now waits for the personal project to be created, for up to 10 seconds, and then goes on. If the creation takes longer, the request is refused as before and the next request works, because the creation is not cancelled. Accounts that cannot have a personal project, such as system users, do not wait. Nothing changes for an account that already has its personal project.
