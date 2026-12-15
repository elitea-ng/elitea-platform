---
date: 2026-12-15
---
## Secrets from an AI assistant are typed in Settings, not in the chat

The project's MCP secret tools no longer take a secret's value. Asking an assistant to create or replace a secret now gives you a link to Settings › Secrets, with the row ready for you to type the value, and the `{{secret.NAME}}` reference to use once you save it. The value never passes through the model or the conversation. See [Project settings](/menus/settings/project-settings#secrets-and-ai-assistants-mcp).
