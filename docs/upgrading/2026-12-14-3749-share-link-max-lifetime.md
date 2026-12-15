# Share links: the administrator sets the longest lifetime (#3749)

**What changed.** A new platform section, `share_links`, with one key,
`share_link_max_lifetime`: `1d`, `7d`, `30d` (the default, and the value of a
workspace that never saved it), `90d`, `1y` or `never`. It is edited under
Configuration > Share Links (`platform.config.manage`) and every save writes a
`config.changed` security audit event (action `config.share_links.changed`).

- Creating a share link (`POST .../shared_chat_links/prompt_lib/...`) accepts
  `expiry` `1h`, `1d`, `7d`, `30d`, `90d`, `1y` or `never`, and refuses with 400
  one longer than the setting. `never` is accepted only while the setting is
  `never`. An absent expiry is 7 days, or the setting when that is shorter.
- `expires_at` of a link is `null` for a link with no expiry, in the owner's
  listing, the create answer and the anonymous view. A client that formats the
  date must handle `null`.
- Platform settings (`GET /elitea_core/platform_settings/prompt_lib`) carry
  `share_link_max_lifetime` for the share dialog.
- **Lowering the setting does not shorten links already issued.** Existing
  links keep their dates; revoke a link to end it.

**Migration.** `shared/0393_shared_chat_links_nullable_expiry.sql` drops NOT NULL
from `elitea_chat.shared_chat_links.expires_at`. It is a metadata-only change,
safe to apply while serving. After it, `NULL` means no expiry: the anonymous
lookup, the listing and the expiry index all treat it so. An older Main binary
running against the migrated database would fail to read a `NULL` expiry, so
upgrade Main before anyone sets the setting to `never`.

**Who is affected.** Administrators (a new section; the default keeps today's
30-day ceiling) and API clients of the share-link routes.
