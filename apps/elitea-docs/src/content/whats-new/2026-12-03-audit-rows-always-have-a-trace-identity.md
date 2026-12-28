---
date: 2026-12-03
---
## Every audit event is a trace

Audit Trail now shows every recorded event in the default Traces view, including device sign-in revocations, agent actions, steering messages, egress decisions, browser session changes and kill switch tests. Before, only events recorded during a request had a trace id, and the default view left the others out. Every new row now gets a trace id. Rows stored earlier without one are shown as traces of their own. See [Traces and spans](/console/audit-trail#traces-and-spans).
