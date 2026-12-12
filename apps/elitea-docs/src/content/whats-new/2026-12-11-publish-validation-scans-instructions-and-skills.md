---
date: 2026-12-11
---
## Publish validation scans instructions and attached skills

**Placeholders and secrets now block publishing.** When you publish an agent, the Validation step scans its instructions, each sub-agent's instructions and the content of every attached skill. Placeholder text such as `TODO` or `Lorem`, and a value that looks like a secret or an API key, are critical issues, so the version cannot be published until you remove them. A finding about a skill names the skill, and no finding repeats a secret. See [Publish agents and skills](/how-tos/agents-pipelines/publishing).
