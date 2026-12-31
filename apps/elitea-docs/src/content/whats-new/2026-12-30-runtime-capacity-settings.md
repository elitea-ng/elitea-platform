---
date: 2026-12-30
---
## More room for many agent runs at once

Large installations can now set how many agent runs the platform carries at the same moment. The streams between the worker and elitea-main allow 32 runs each by default, and open streams are kept when a connection reaches its age. The queue that holds started runs publishes at once when it has a full batch, wakes the moment a run is admitted, and lets several elitea-main pods take different commands. Its limits (messages, bytes, pending and waiting pulls) are chart settings, and the render checks that the NATS file store can hold them. A start that finds an agent at its limit is answered before any conversation state is loaded, and a repeated start is never refused. A new metric, `admission_queue_age_seconds`, shows how long the oldest admitted run has waited to be published. Streaming an answer takes less work per piece of text. The defaults for small installations do not change. See [Scaling](/deployment/scaling#the-command-queue-and-its-limits) and the upgrade notes for the migrations `0453` and `0454`.
