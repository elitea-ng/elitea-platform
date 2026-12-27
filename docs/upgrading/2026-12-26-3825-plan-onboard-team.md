# Agentic administration: the plan_onboard_team tool

What changed: the administration MCP endpoint gains `plan_onboard_team`, which prepares a new project, the people who join it with one project role each, an optional monthly budget and, optionally, the same people in existing projects. It is listed only while *Allow plans* is on. Applying a plan calls the console's own routes as the person (project create, the members route with its invitation, the budget), so validation, permission and audit are the same. Every plan of the tool needs the person's confirmation on its page, whatever its size. The plan is stale when the project name is taken, an address has joined or a role was removed. The plan shows the project's name beside its id and what each role allows, and it is stale when a role gains or loses a permission. The tool never gives an administration role, and refuses a custom role that holds an administrator right. The steps after the project take its id from the step that made it, never from its name.

Who is affected: deployments with *Allow plans* on. With it off nothing changes. No migration, no change to the REST contract, no change for the desktop or mobile apps.

What to do: nothing. Confirm a plan on its page before the client applies it.
