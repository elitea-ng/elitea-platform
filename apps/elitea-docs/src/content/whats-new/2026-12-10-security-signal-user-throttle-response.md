---
date: 2026-12-10
---
## Detection rules can throttle a person

**A rule that fires can slow the person it names.** A detection rule override can now bind the response `throttle_user`: when the rule fires on server-side signals about a person, Elitea adds a user throttle for that person (5 requests a minute for an hour by default, at most 60 a minute and one day) and removes it at its expiry. A reviewer with `llm.policy.manage` can also throttle a person from a signal with the new `throttle_user` action. Responses are off until you bind them, never apply to a person the signal names as affected, and each start and end is a `resource.user_restricted` signal and an audit event. You can list the responses and end one early. See [Responses](/console/enterprise-controls/security-signals#responses).
