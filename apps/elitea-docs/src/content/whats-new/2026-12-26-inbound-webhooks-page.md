---
date: 2026-12-26
---
## An Inbound webhooks page, and a dialog for run without asking

**Settings > Inbound webhooks** lists the webhooks of a project: what each one runs, its owner (for an administrator), whether it runs without asking, and the old triggers that end at the switch. Runs that wait for an answer are on an **Action needed** card, and only the owner of the webhook can answer them. The owner of an agent webhook makes a grant in a dialog that shows each tool a run would stop at, and says why a tool cannot be named. Making a grant replaces the secret and shows the new one once. A box that is not ticked for you carries the warning that private data can be posted to a place the outsider can read. Withdraw, Withdraw all and the project switch ask before they act. The agent and pipeline editors use the same list. See [The Inbound webhooks page](/how-tos/credentials-toolkits/inbound-webhooks-page), [Run without asking](/how-tos/credentials-toolkits/run-without-asking) and [Move a sender to a webhook](/how-tos/credentials-toolkits/move-a-sender-to-a-webhook).
