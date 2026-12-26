---
date: 2026-12-26
---

## The upgrade to GUIDs checks stored keys, vaults and settings before it stops the platform

The upgrade now reads the running database, without writing, before anything is stopped. It refuses early, with a clear message, what it would otherwise refuse inside the window: a stored key or document in a form it cannot rewrite, a tenant migration history that is not the history of this release, a sealed secret or a project vault that does not open with the configured keys, and a missing setting that the new server needs to start (the public address when a native client is registered, the session key when single sign-on is configured).

The upgrade also reads more stored data than before. Permission trimming keys, run-chain settings that are stored as encoded text, and keys of stored files are converted or checked, and a check constraint that has another name but the same definition no longer counts as a difference from a fresh install. A project created later than the others no longer stops the upgrade because its migration texts were recorded in their current form.

The self-check of the new server now fails when a stored vault does not open.
