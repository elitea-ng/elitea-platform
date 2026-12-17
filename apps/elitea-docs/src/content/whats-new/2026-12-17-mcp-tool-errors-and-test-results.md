---
date: 2026-12-17
---
## MCP tool errors say what to fix, and test results read cleanly

When an MCP's tools cannot be loaded, the message now says why: the host name does not resolve, the server refused the connection, its certificate is not trusted, it did not answer in time, or it answered an HTTP error such as 404 for a wrong path. Opening a saved MCP whose server is down shows the same kind of sentence instead of "The tool list did not load". In **Test Settings**, a tool's result starts with the tool name and how long the call took, a text result shows with its line breaks instead of as raw JSON, and **Clear the result** empties it. This works on the web and desktop apps. See [Remote MCP](/integrations/mcp/remote-mcp#common-issues) and [Test toolkit tools](/how-tos/credentials-toolkits/test-toolkit-tools).
