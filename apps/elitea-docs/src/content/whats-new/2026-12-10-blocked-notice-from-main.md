---
date: 2026-12-10
---
## Typed blocked notices from Elitea

**Elitea now sends the blocked notice.** When a content guardrail blocks a message or an answer, the guardrail notices route returns the typed notice with the support reference of the refusal. A person can quote the reference to an administrator, who looks it up. When a run stops because of a rate limit, a used-up budget, a run cap or a refused access, the failure event carries a notice of that kind, so the web chat, the desktop app and the mobile app show the same notice for each refusal. See [Content controls: What Elitea sends](/console/enterprise-controls/content-controls#what-elitea-sends).

**Choose whether a notice names the control.** The new `notice_show_control_name` key in the security signals configuration is off by default, so a notice names only the kind of control. Turn it on to also show the name an administrator gave the guardrail. A notice never names what the control matched. A notice says the refusal was reported exactly when the sign-in security notice is shown.
