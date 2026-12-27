# Administration MCP conformance client (#3819, ADR-0064 M0.10)

**What changed.** The repository has a test client for the administration MCP endpoint, `conformance/adminmcp`. It signs in as each built-in administration role, reads, and ends its sessions, in CI, against the browser test stack. This is a test only. No product code, setting or migration changed.

**Who is affected.** Nobody who runs the platform. A deployment you operate keeps its settings as they are.

**What to do.** Nothing. If you keep your own copy of the browser test stack's seed, note that it now also sets `agentic_administration.personal_data_external` to true, so that the client can read views of people and projects. How to run the client is in the development guide, page "Run the browser test stack".
