---
date: 2026-12-27
---

## Configuration is a short list, and each setting is on the page of its subject

The admin Configuration page now lists only the settings that have no other subject, in the order people use them: Banner, Maintenance, Help center, Support assistant, Voice features, Analytics, Share links, Markdown image hosts, Agentic administration and Coding clients. It is one plain list and one form. No row of it opens another page.

The other settings moved to the page they belong to: Guardrails, Agent publishing, Skill publishing and the Circuit breaker to Agent rules; MCP settings and MCP servers to Toolkits, on the Settings tab; Web search to Providers and models; Session policy and Entitlement export to Access, on the Settings tab; Security signals to Security signals; and the native client settings to Client applications. A person whose roles may read only one of these settings sees the page with that setting, and nothing more, and a person who could only export entitlements no longer sees an empty Configuration page. Roles, setting ids and stored values are unchanged, and the old Configuration addresses open the new place. Admin search finds every setting.

Agent rules has one tab for each heading (Limits, Approvals, Publishing and instructions, Toolkits and runtime), each with its own address. A section shows Save and Discard only while it has a change, and the buttons name their section for screen readers. A list that comes from a fixed set is a group of checkboxes, a choice shows a plain name instead of the stored word, numbers have a narrow box with the unit beside it, and the circuit breaker limits are one table of rules by risk tier. The texts of every form are shorter; the details that no longer sit beside a field are on the Features and configuration page of the admin guide. Choosing another section, or another tab of Agent rules, while a section has unsaved changes asks first, and one question covers two changed sections. After a save the focus moves to the message. A stored value that a list no longer offers stays ticked, marked as not offered any more, until you remove it.
