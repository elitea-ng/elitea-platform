---
date: 2026-12-16
---
## Inventory reads a file again when the model failed on it

When the model failed on part of a file during an Inventory ingestion, the file was still recorded as read, and later runs skipped it until a full rebuild. Now such a file is read again by the next run, and the source shows **Done** with how many files failed. A spent LLM budget or a refused model credential now stops the ingestion at once with a message that says so, instead of retrying every remaining file. See [Inventory](/integrations/apps/inventory#common-issues).
