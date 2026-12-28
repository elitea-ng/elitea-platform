---
date: 2026-12-27
---

## The management place is called Console, at new addresses

The place where administrators manage the platform is called **Console**. The account menu entry **Admin portal** is now **Console**, menu paths read **Console › Users** instead of **Admin › Users**, and the documentation section **Admin** is now **Console**. A person who holds an administration role is still an administrator, and the roles keep their names.

The addresses changed with the name:

- The pages are at `/console` (before: `/admin/app`). Every page of the console is under it, for example `/console/users`.
- The API of the console is under `/api/v2/console` (before: `/api/v2/admin`). The capability document is `GET /api/v2/console/capabilities` (before: `/api/v2/admin/console`). Where a route took the word `administration` as the value of its `{mode}` or `{scope}` segment, the value is now `console`, and the old value is refused.
- The MCP endpoint for agent clients is `/mcp/console` (before: `/mcp/admin`). Sign-ins issued for the old endpoint no longer work.
- The documentation pages of the section are at `/console/...` (before: `/admin/...`).

Names that store something did not change: permission names such as `admin.auth.users`, role names such as `super_admin`, the audit event types and the stored mode `administration`.

The old addresses do not redirect. They answer as any other unknown address does. What to change:

- **Bookmarks and links** to console pages or to documentation pages: open the same page under `/console`.
- **MCP clients:** add the server again with the address `https://<your deployment>/mcp/console` and sign in again.
- **Scripts, proxies and access policies** that name `/admin/app` or `/api/v2/admin`: name `/console` and `/api/v2/console`.
- **E-mails and access notices sent before the change** hold the old address and open the page for an unknown address. The notices in the bell stay valid.

The upgrade note of this release lists the same changes for operators. The client contract stays at major 2: the desktop and mobile apps keep working, and their endpoint label for an agent sign-in reads **Console** for the new endpoint.
