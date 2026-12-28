---
date: 2026-12-06
---
## Credential and personal data guardrails read look-alike characters

The built-in `secrets` and `personal_data` guardrail detectors now find a value written in full-width characters, such as `＋４４ ２０ ７９４６ ０９５８` or `jane＠corp.io`, or split by zero-width characters, and a `mask` action replaces the whole value. Adjacent values, such as two IBANs separated by a space, are each found. Masked security signal excerpts hide the same values. See [Content controls](/console/enterprise-controls/content-controls).
