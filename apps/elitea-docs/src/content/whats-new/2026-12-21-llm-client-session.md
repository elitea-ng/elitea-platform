---
date: 2026-12-21
order: 5
---

## Request log: see which client session made a model call

A client that calls the LLM gateway can name its session in the `X-Elitea-Client-Session` header, and the request log shows the name as **Client session**. An administrator can then see which session caused a spike. The value is a label: it changes no permission, budget or route, and the model provider does not get it. See [LLM proxy](/console/llm-proxy).
