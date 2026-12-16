---
date: 2026-12-16
---
## Inventory reads a file again when the model failed on it

When the model failed on part of a file during an Inventory ingestion, the file was still recorded as read, and later runs skipped it until a full rebuild. Now the next run reads such a file again. The source shows **Done** with a warning that says how many files failed. A spent LLM budget, a refused model credential or a refused model access now stops the ingestion at once, with a message that says so, instead of retrying every remaining file. If that happens after every file was read, the files read are saved. See [Inventory](/integrations/apps/inventory#common-issues).
