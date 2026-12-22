---
date: 2026-12-21
order: 5
---

## Toolkits and MCPs: cut lists, clear reasons, and older MCPs that save

The GitHub file lists no longer fail in a repository with too many files. They return the files that fit, say that the list is cut, and tell how to get the rest. In a pipeline, a text variable now takes a list or an object from a tool as JSON text.

The generic Confluence and Jira calls take any JSON value as the body of a write, for example an array of labels. The Postman toolkit reads collections where folders or requests share a name, names the request that it did not find, and shows an empty value as empty instead of `<redacted>`. When you test a toolkit, the result shows the reason the tool gives, not only that it failed.

An MCP saved before a setting existed opens with the default of that setting and can be saved again. When an agent cannot answer because a toolkit in the chat was deleted, the message names the toolkit to remove. See [GitHub](/integrations/toolkits/github_toolkit), [Postman](/integrations/toolkits/postman_toolkit) and [Remote MCP](/integrations/mcp/remote-mcp).
