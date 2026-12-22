---
date: 2026-12-21
order: 3
---

## Admin console: set the platform keys of the web search providers

**Models and spend › Providers and models** has a new tab, **Search and web providers**. It lists Tavily, Firecrawl, Brave Search, DuckDuckGo Instant Answers and Shodan with a switch to enable each, whether the platform has a key for it, and the actions on that key: **Set key**, **Test connection** and **Remove key**. A key set here is used by every project that has no credential of its own for that provider. It is sealed in the vault and never shown again. Shodan accepts only a project's own key. Setting or removing a key asks for a reason, and the Web Search section of **Configuration** links to the tab.
