---
date: 2026-12-20
order: 2
---

## A switchboard for agentic administration, off by default

**Configuration** has a new section, **Agentic Administration**, which holds every switch of the upcoming way to administer Elitea from an MCP client or an assistant in the console. It is off on every install, only global administrators can see or change it, and turning anything on or raising a limit is recorded as a security signal. Limits have ceilings in code, and a deployment that never wants the feature can force it off with one environment flag. Nothing is served yet: the section ships first so that the feature can only ever be opened on purpose.
