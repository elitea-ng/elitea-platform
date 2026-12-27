---
date: 2026-12-27
---

## Every list in the console is the same table

The lists of the management console (users, projects, budgets, secrets, models, the audit and security pages and the rest) now share one table. The header stays in place, a list that cannot be read says so with a **Try again** button instead of showing an empty table, and the row buttons sit at the right end, **Edit** first and **Remove**, **Delete** or **Revoke** last, each named after its row for a screen reader. Dates read the same on every page. Long lists such as users and projects still sort and page on the server. **Remove** ends a link and leaves the thing itself (a SCIM group binding, an identity provider or native client entry, a retention override for one project, a catalogue entry), and **Delete** is only for what no longer exists afterwards. **Edit price** is now **Edit**; the buttons keep their old names, now followed by the name of the row, so scripts that click a button by its name need the new form such as "Remove: Research team".

In a narrow window a column that no longer fits is not dropped: its value reads as "Label: value" under the first cell of the row, and a control in it still works. A list that is refreshing (a new page, sort or search) keeps its rows and shows a thin line above the table. A list that could not be read says so in the table with **Try again**, never as "nothing matches". A button you may not use says why when you point at it, and a screen reader reads the reason. Times that record an event, such as the audit pages, the kill switch, tasks and legal holds, now show seconds. **Activate**, **Deactivate**, **Resume**, **Release**, **End now**, **Decide** and **Test** are text buttons; the request buttons on the access requests page now name who asked.

