---
date: 2026-12-14
---
## Security signals: edit notification routes in the console

**Decide who hears about which signals.** The Security signals **Rules** tab lists the notification routes under the rules, and a holder of `security.signals.manage` can add, edit and delete them: the minimum severity and confidence, the categories and projects a route is limited to, whether every floor-type and derived signal matches, the recipients (holders of a permission, roles, or named people found by name), the channels and the hourly rate cap. The default route cannot be deleted or narrowed below the floor types: the form blocks those changes and says why. A change that narrows or removes a route warns before you save it and raises `platform.control_disabled`. See [Editing routes](/console/enterprise-controls/security-signals#editing-routes).
