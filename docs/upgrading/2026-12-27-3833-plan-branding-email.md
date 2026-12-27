# Agentic administration: the plan_branding_and_email tool

What changed: the administration MCP endpoint gains `plan_branding_and_email`, which prepares a change of the branding (the fields named, or a reset) and of the outbound e-mail settings. It is listed only while *Allow plans* is on. Planning reads the stored settings and makes no outbound connection. A reset of the branding is dangerous and a plan that changes the e-mail settings is always confirmed by the person on the plan page, because the relay is an outside endpoint. The login secret of the relay is never an argument: the person enters it in a slot on the plan page, which needs the permission `platform.email.manage` and no permission of the secrets. A secret that is kept does not follow the relay to a new host, port or TLS mode, as on the E-mail page. The Branding section is no longer planned by `plan_update_configuration_section`; this tool plans it.

Who is affected: deployments with *Allow plans* on. With it off nothing changes. No migration, no change to the REST contract, no change for the desktop or mobile apps.

What to do: nothing.
