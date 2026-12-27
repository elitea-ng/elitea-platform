# Agentic administration: the plan_toolkit_access tool

What changed: the administration MCP endpoint gains `plan_toolkit_access`, which prepares the availability of a toolkit type (with the projects of a restricted one), an entry of the pre-built MCP server catalogue, and the approval or rejection of a submitted connector request. It is listed only while *Allow plans* is on. It reads stored rows and never calls the server it is asked to allow, and it has no field for a client secret. Every plan of the tool needs the person's confirmation on its page. Applying a step calls the console's own routes as the person.

Who is affected: deployments with *Allow plans* on. With it off nothing changes. No migration, no change to the REST contract, no change for the desktop or mobile apps.

What to do: nothing. Do not connect the administration server to an assistant that also reads untrusted servers or pages, and read the address of each server in the plan before you confirm it.
