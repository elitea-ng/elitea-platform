# Console: the management place is called Console, at new addresses (#4671)

**What changed.** The place where administrators manage the platform is called **Console**, and its addresses changed with the name. The old addresses are not served and do not redirect: they answer as any address that nothing serves.

| What | Address now | Address before |
|---|---|---|
| The pages | `/console` | `/admin/app` |
| The API | `/api/v2/console/...` | `/api/v2/admin/...` |
| The capability document | `GET /api/v2/console/capabilities` | `GET /api/v2/admin/console` |
| The MCP endpoint for agent clients | `/mcp/console` | `/mcp/admin` |
| The documentation section | `/docs/console/...` | `/docs/admin/...` |
| The signal detail read of an app | `GET /api/v2/security_signals/{signal_id}` | `GET /api/v2/admin/security_signals/{signal_id}` |

In a route that takes the mode as a path value (`{mode}` or `{scope}`), the administration mode is written `console`. The stored mode, the permission names, the role names, the token scopes and the audit event types do not change, and a request body that names the mode still says `administration`.

**Who is affected.**

- Operators with a proxy, a web application firewall, an access policy, a monitor or a script that names `/admin/app`, `/api/v2/admin` or `/mcp/admin`.
- Administrators with bookmarks or saved links to console pages or to documentation pages.
- People who connected an MCP client to the console: those sign-ins end with this release (a migration revokes them with the reason of the switch-off) and the client has to sign in again at the new address.
- People who use the mobile app of 9.0.1 or earlier: the page with the details of a security signal opens after the app is updated. Everything else in the app keeps working; the client contract stays at major 2 (the minor is 2.2).
- Receivers of the audit export: the values of `action` and `http_route` of rows written from this release name the new route (`POST /api/v2/console/...`). Rows written before keep the route they were written with. The event types and the field names do not change.
- E-mails and access notices sent before the upgrade hold the old address and open a page that does not exist. A notice that was queued but not sent yet is built with the new address when it goes out.

**What to do.**

1. Change the address in every proxy rule, firewall rule, access policy, monitor and script that names `/admin/app`, `/api/v2/admin` or `/mcp/admin`. The ingress of the chart needs no change: it routes `/`. No sign-in provider needs a change: the registered redirect addresses do not name the console, and the cookies are set for `/`.
2. Tell administrators to open the console at `/console` and to replace bookmarks.
3. Add the MCP server again in each agent client with the address `https://<your deployment>/mcp/console`, and sign in again.
4. Rules of an audit receiver that match `/api/v2/admin` have to match `/api/v2/console` as well, for as long as rows of both ages are kept.
5. Upgrade the server first, then ask people to update the desktop and the mobile app. A new mobile app shows the details of a security signal only on a server of this release.

The role suggestion of the console reads the audit of the last 90 days. It reads a row written before this release as the route it became, so the suggestion stays complete.
