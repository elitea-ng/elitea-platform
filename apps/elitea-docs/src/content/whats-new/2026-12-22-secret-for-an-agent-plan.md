---
date: 2026-12-22
---

## Give a secret to a plan, not to the agent

When a change that an AI client plans needs a secret, such as a provider key, you now enter it on a page of the admin console. The agent never sees it. The secret waits encrypted until the plan is applied, and it is deleted when you discard the plan or the plan expires or fails. If an agent sends something that looks like a key, the call is refused.
