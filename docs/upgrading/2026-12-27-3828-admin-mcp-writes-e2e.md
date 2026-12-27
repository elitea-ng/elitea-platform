# Administration MCP write journeys in the browser test stack (#3828, ADR-0064 M1)

**What changed.** The conformance client in `conformance/adminmcp` now also runs the write journeys of the administration MCP endpoint as every built-in role, and a browser journey confirms, fills and applies plans on the pages of the console. This is a test only. No product code, setting or migration changed.

**Who is affected.** Nobody who runs the platform.

**What to do.** Nothing. If you keep your own copy of the browser test stack's seed, note that it now also raises the plan and apply limits of agent administration (`rate_limit_plans_per_hour`, `rate_limit_applies_per_hour`) to their ceilings, in that stack only. How to run the journeys is in the development guide, page "Run the browser test stack".
