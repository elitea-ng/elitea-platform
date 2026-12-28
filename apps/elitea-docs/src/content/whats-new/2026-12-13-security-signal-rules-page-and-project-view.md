---
date: 2026-12-13
---
## Security signals: the Rules tab and the project security view

**Tune the detection rules in the console.** The admin console's **Security › Security signals** item has a **Rules** tab. It lists every detection rule with what it groups by, what it counts, its threshold, window, minimum confidence, severity, state and last fire. A holder of `security.signals.manage` turns a rule on or off, changes its threshold, window and minimum confidence, or resets it to its defaults. A change that weakens detection says, before you save it, that it raises a `platform.control_disabled` signal. No rule can be deleted. See [Rules](/console/enterprise-controls/security-signals#rules).

**A project's own signals in its settings.** A project administrator sees the project's security signals in the project's **Settings › Security**, with the same list and detail as the console, for that project only. See [The project security view](/console/enterprise-controls/security-signals#the-project-security-view).
