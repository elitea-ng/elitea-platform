---
date: 2026-12-29
---
## Web search knows today's date and reads empty options as not given

The search tools of the **Web search** and **Tavily** toolkits now tell the model today's date (UTC), so it can judge how recent a result is. Each result of **Web search** carries `today`, and the result of the Tavily toolkit begins with it. Tavily also reports the date of a result when it has one. With Tavily as provider, `country` and `language` are honoured. An optional argument that a model sends empty counts as not given, and a wrong value is still refused.

In **Test settings** of a toolkit, an optional field you leave empty is no longer sent, so a tool such as `web_search` can be run from its page. **Strict Options** is shown ticked when you create a Web search toolkit, as it is stored, and **Default Search Provider** is a choice. In **Console › Providers and models › Search and web providers**, a stored and sealed key now reads **Key set**. A Tavily call that reports no credits for a small page read is billed one credit.
