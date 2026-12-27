# Agentic administration: the plan_user_lifecycle tool, and plans end with their person

What changed: the administration MCP endpoint gains `plan_user_lifecycle`, which prepares to suspend, reactivate or remove people. It is listed only while *Allow plans* is on. Each step calls the route of the Users page, so the last administrator, the reserved break-glass account and the elevation rules decide as they do for the page, and the plan is refused while it is made when it would take the last administrator. A suspension and a removal are dangerous and the person confirms them on the plan page. Names and addresses are personal data in the plan. The tool never gives or takes an administration role. Separately, and for every way an account ends (the Users page, a removal, a plan of this tool), a suspension or a removal now also expires the open plans of that person in the same transaction, with the outcome code `person_suspended`. Before, such a plan stayed open until its time ran out and was refused when applied.

Who is affected: deployments with *Allow plans* on. With it off nothing changes. No migration, no change to the REST contract, no change for the desktop or mobile apps.

What to do: nothing. A SIEM or a report that reads the outcome codes of plans may want to know the new code, `person_suspended`.
