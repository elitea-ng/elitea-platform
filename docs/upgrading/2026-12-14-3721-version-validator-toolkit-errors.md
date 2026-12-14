# API: the version validator reports toolkit credential failures (#3721)

**What changed.** `GET /api/v2/elitea_core/version_validator/prompt_lib/{project_id}/{application_id}/{version_id}`
(`validateApplicationVersion`) now answers `{"valid": bool, "toolkit_errors": [...]}`.
It still always answers 200, and `valid` still means "the version exists and
belongs to the application".

`toolkit_errors` has one entry per attached toolkit whose credential does not
resolve (`type: value_error`) or that the provider rejected
(`type: connection_error`, `reason: auth_failed`), in the first platform's
shape: `loc` is `["tools", <tool id>, "__root__"]` and `msg` is a fixed
sentence. It never carries provider text or secret values. Sub-agents and MCP
toolkits are not checked, and a check that reaches no verdict about the
credential (provider unreachable, no probe for the type, the check not
composed in this deployment) reports nothing.

**Cost.** Each call runs the same connection check as the toolkit page's
Test connection: at most 20 credential references per version, 4 at a time,
12 seconds in all, through the toolkit check's egress allowlist
(`ELITEA_TOOLKIT_CHECK_ALLOWLIST`). The agent editor calls it when an agent
opens and when a toolkit card's refresh button is selected.

**Action.** None. A client that reads only `valid` sees no change.
