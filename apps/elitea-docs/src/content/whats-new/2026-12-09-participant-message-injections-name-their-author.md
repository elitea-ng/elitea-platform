---
date: 2026-12-09
---
## A prompt injection in another participant's message names its author

Another person can write an attack in a message in a shared conversation. When your agent's run reads it, Elitea now records a `content.prompt_injection` against you. Its provenance is the participant's message, and it names the person who wrote it. The same attack in your own people-only message is your own `content.jailbreak`. Before, Elitea recorded such a finding as coming from a tool result, with no author. See [Author marks](/console/enterprise-controls/content-controls#author-marks).
