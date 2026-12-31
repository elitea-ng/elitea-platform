---
date: 2026-12-30
---
## Streamed answers use fewer frames and look the same

While an agent answers, the text now reaches the chat in somewhat larger steps. The first words still appear at once, and the text is the same text in the same order, including before a tool call, a pause or the end of the answer. When you press Stop, the last tenth of a second of text may not appear. Behind the scene the worker sends about half as many frames for a streaming answer, which lets one worker serve more chats at the same time. Two settings under `worker.runtime`, `outputDeltaFlushMillis` and `outputDeltaFlushBytes`, change the step; 0 for the first brings back one frame per piece of text. Set a non-default value only after every worker is updated.
