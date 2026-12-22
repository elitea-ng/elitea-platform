---
date: 2026-12-19
---
## Agents can wait for CI

An agent with a GitHub toolkit can now wait for a pull request's CI with **Wait for CI**. The run pauses while CI runs and uses no model and no worker; when CI finishes, times out or the pull request gets a new commit, the agent continues by itself in the same conversation and reads the result: what passed, what failed and a link to the first failure. Elitea checks GitHub on its own, so nothing has to reach Elitea from the internet. **Stop** ends a wait. The factory Lead now waits for CI instead of ending its turn. See [Waiting for CI](/integrations/toolkits/github_toolkit#waiting-for-ci).
