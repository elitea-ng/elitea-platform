---
date: 2026-12-16
---
## The Jira toolkit form shows its real settings, and pinned skills come first

The **Jira** toolkit form now shows **Api Version**, **Limit**, **Labels** and **Advanced Settings** (**Verify SSL**, **Additional Fields** and **Custom Headers**), the settings the toolkit uses when an agent runs. It no longer shows the **Url**, **Username** and **Password** fields, which nothing read: the Jira address and the account come from the selected credential. A Jira toolkit saved with those fields still opens and saves, and its next save removes them. To run, the toolkit needs a Jira credential: one saved with a credential runs as before, and one saved without a credential does not run until you pick one under **Jira Configuration**. A token typed in plain text into **Custom Headers** is refused at save; put it in a secret and use the secret reference instead. See [Jira](/integrations/toolkits/jira_toolkit).

On the **Skills** page, a skill you pin now moves to the top of the list in every sort, as on the **Agents** and **Pipelines** pages, and goes back to its place when you unpin it. See [Organizing entities](/how-tos/entity-management/organizing-entities#your-pinned-group).
