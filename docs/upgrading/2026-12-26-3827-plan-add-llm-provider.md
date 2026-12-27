# Agentic administration: the plan_add_llm_provider tool

What changed: the administration MCP endpoint gains `plan_add_llm_provider`, which prepares a global LLM provider, its models and prices, an optional default model and an optional connection test. It is listed only while *Allow plans* is on. Planning makes no outbound call. The plan is critical, so a client never applies it: `apply_plan` answers the link to the plan page. The provider step has a key slot that the person fills on a page of the deployment with the permission `llm.catalogue.manage`, and no key appears in a plan, a result, an audit event or a log.

Who is affected: deployments with *Allow plans* on. With it off nothing changes. No migration, no change to the REST contract, no change for the desktop or mobile apps.

What to do: nothing. Apply the plan on its page after you enter the key.
