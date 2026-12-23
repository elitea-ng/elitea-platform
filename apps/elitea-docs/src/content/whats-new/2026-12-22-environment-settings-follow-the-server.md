---
date: 2026-12-22
---

## Settings follow the server's public project

The Settings menu, its redirect and the Personal Tokens page now ask the same question the Environment page does: is this the public project the server names? Before, the menu compared against a value baked into the web build, so on a deployment where the two differed the public project could show an Environment tab with an empty page, and the real public project could hide the tab and send you elsewhere. While the answer is loading, those three sections are left out and nothing redirects. The server's permission checks are unchanged.
