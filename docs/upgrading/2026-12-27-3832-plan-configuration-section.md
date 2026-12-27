# Agentic administration: the plan_update_configuration_section tool

What changed: the administration MCP endpoint gains `plan_update_configuration_section`, which prepares a change of the values of one Configuration section. It is listed only while *Allow plans* is on. The plan shows each changed field before and after, makes no outbound call, and names the entry of the section's own action, so turning Maintenance on is a dangerous plan the person confirms on the plan page and turning it off is an ordinary one. The permission of the section is asked at the plan and at the apply. The tool never changes the Break-glass policy, the Agentic administration switches or the Coding clients section, never sets a field that holds a credential, and does not plan a section whose editor is a page of its own. A critical step that a client applies after the person's approval is now opened for the approved action only: the approval names the action, so on a route that carries many actions (the Configuration sections) it opens no other.

Who is affected: deployments with *Allow plans* on. With it off nothing changes. No migration, no change to the REST contract, no change for the desktop or mobile apps.

What to do: nothing.
