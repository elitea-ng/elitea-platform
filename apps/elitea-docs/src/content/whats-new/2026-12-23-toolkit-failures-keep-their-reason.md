---
date: 2026-12-23
---

## Toolkit failures keep their reason

When a Jira, Azure DevOps, SharePoint, SQL or Gmail (SMTP) tool fails, the agent now gets an error with the reason, up to 1000 characters. Before, some of these came back as a normal answer that started with `Error`, or lost the reason. Credentials, tokens and request headers are never in the text. Some Azure DevOps refusals still come back as a plain answer.
