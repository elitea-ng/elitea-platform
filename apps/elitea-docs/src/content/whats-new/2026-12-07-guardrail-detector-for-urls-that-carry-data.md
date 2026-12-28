---
date: 2026-12-07
---
## A guardrail detector for links that would send data to an unknown host

Administrators can add the `exfil_url` detector to an output guardrail entry. It finds a link or an image in a model answer whose address carries data to a host outside a list the administrator sets, for example an image that an injected instruction asked the model to write, and masks, blocks, flags or warns about it before the answer reaches the chat. Streamed answers are covered too. See [URLs that carry data out of an answer](/console/enterprise-controls/content-controls#urls-that-carry-data-out-of-an-answer).
