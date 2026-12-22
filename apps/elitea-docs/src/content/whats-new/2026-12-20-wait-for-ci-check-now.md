---
date: 2026-12-20
---
## Check now and Continue now on a wait for CI

A run that waits for CI now shows a waiting card in the chat: the pull request, when Elitea last checked and how many checks are still running. **Check now** checks GitHub at once, and **Continue now** continues the run before CI finishes, with the unfinished checks marked pending. When the run continues, a line says why, for example "CI finished: 2 failed, 15 passed. Continuing." Where GitHub can reach Elitea, an administrator can also turn on an optional signed webhook that makes the next check happen as soon as CI ends; with it off, nothing changes. See [Waiting for CI](/integrations/toolkits/github_toolkit#waiting-for-ci) and [Make a wait for CI end sooner](/how-tos/credentials-toolkits/webhooks-and-triggers#make-a-wait-for-ci-end-sooner).
