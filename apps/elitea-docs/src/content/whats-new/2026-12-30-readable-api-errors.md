---
date: 2026-12-30
---

## Failed requests show the reason, not a request line

When the server refuses a request, the page now shows the reason that the server gives. For example, a plugin ZIP with a skill that has no description names that skill. Before this change, some pages showed a raw line such as "eliteaFetch: 400 from ...".

If the server gives no reason, the page says that the server refused the request and gives the status. A lost connection and an ended session have their own sentences.

This applies to the Agents, Pipelines, Toolkits, Apps, user invite and agent import pages.
