# Main: the read tool of the e-mail settings (#3831, ADR-0064)

**What changed.** The administration MCP endpoint and the console assistant gain a
read tool, `read_platform`, with one view, `email_settings`. It makes the same
`GET /api/v2/console/email/console` as the console page, with the live permission
of the person (`platform.email.manage`). The tool is listed only for a person who
holds that permission. The answer says whether a login password is set and never
holds it. The contract has the operation `getAdminEmailSettings` for this route.

**What to do.** Nothing. This tool needs no migration of its own.
