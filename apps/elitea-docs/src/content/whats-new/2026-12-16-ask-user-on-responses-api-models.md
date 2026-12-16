---
date: 2026-12-16
---
## Ask User works again on GPT-5-named models served by vLLM

With **Ask User** switched on, a chat on a model whose name starts with `gpt-5` (for example an alias such as `global.openai.gpt-5.6-terra` served by vLLM) ended with "The runtime operation failed." (`INTERNAL`) when the model asked its questions, and no question card appeared. Such a model goes through the Responses API, where some servers return every tool parameter as text, and the questions arrived as text instead of a list. The runtime now reads the list from that text, so the run pauses and the question card shows again. Other tools on these models also get their numbers, lists and objects back with the right types. See [AI Providers](/menus/settings/ai-providers#tool-calls-through-the-responses-api).
