---
date: 2026-12-18
---
## Claude-named models on an OpenAI-compatible server work, and a failed answer names its model

A model whose name says Claude or Anthropic but that an OpenAI-compatible server serves (for example a vLLM server or a proxy) now works in chats, agents, nested agents and pipelines. The platform now picks the protocol from the model's credential, not from its name. Before, every answer of such a model failed, and a nested agent on it returned nothing. When a provider answers in a format the platform cannot read, the run now says so and names the model, so you know which model to replace. See [AI Providers](/menus/settings/ai-providers#which-protocol-a-model-is-called-with).
