# Administration: one upgrade guide for the administrative roles and break-glass (#2545, ADR-0059 R3.14)

**What changed.** Nothing in the product. The docs site has one page that
gathers every behaviour change of the administrative roles programme
(ADR-0059) for a deployment that already has administrators:
`deployment/upgrade-administrative-roles` ("Upgrade: administrative roles and
break-glass"). It covers new tokens without administration rights, desktop and
mobile sessions, reasons on dangerous actions, locked built-in roles, changing
your own roles, the subset rule for custom roles, `projects.settings.*` for
administrators, the six-area navigation setting, identity trust for the global
administrator, token scopes from a browser session, tokens on critical
actions, the initial administrators list, the legacy names and the sunset
date. Each section links the upgrade notes of the stories that made the
change, and the page lists every upgrade note of the programme.

The admin guide also has one page per built-in administration role (Global
administrator, Platform administrator, LLM manager, Project administrator, Security
auditor, Emergency access) under `admin/roles/`, and the Break-glass access
page has an operator summary of the two paths and the commands.

**Who is affected.** Operators who upgrade a deployment with administrators.

**What to do.** Read the upgrade page before you upgrade, and follow its
"After the upgrade" list.
