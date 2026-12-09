---
date: 2026-12-09
---
## A prompt injection in another participant's message names its author

An attack in a message that another person wrote in a shared conversation, read in your agent's run, is now recorded as a `content.prompt_injection` against you whose provenance is the participant's message, and Elitea names the person who wrote it. The same attack in a people-only message you wrote yourself is your own `content.jailbreak`. Before, such a finding was recorded as coming from a tool result and named no author. See [Author marks](/admin/enterprise-controls/content-controls#author-marks).
