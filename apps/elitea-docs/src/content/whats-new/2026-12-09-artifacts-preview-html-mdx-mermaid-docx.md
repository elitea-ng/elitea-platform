---
date: 2026-12-09
---
## Artifacts previews draw HTML, MDX, Mermaid and Word documents

The Artifacts file preview now has a **Rendered** mode for more file types. HTML pages draw in an isolated sandbox where their scripts run without reaching Elitea, your session or the network. MDX files render as Markdown with callouts, and nothing in them runs. Mermaid files draw the diagram instead of showing its source. Word documents (`.docx`, up to 10 MB) are shown read-only; older `.doc` files stay download-only. Files named `README` or `CHANGELOG` without an extension open as Markdown.

The preview header also gains **Copy content**, and a refused save now says why, for example when a proxy in front of the deployment blocked it. See [Artifacts](/menus/artifacts#upload-preview-and-manage-files).
