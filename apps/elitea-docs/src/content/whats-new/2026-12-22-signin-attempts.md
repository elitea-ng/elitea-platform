---
date: 2026-12-22
order: 2
---

## Sign-in no longer fails when it was started twice

A sign-in that was started in two tabs, or retried while the first attempt was still open, could stop on the page "Sign-in could not continue". Each attempt now keeps its own cookies, so every attempt finishes. See [Deployment configuration](/deployment/configuration).
