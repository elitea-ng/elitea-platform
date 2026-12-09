# Account menu avatar uses shared colour roles (#3101, ADR-0062)

**What changed.** The account menu avatar no longer reads `background.avatar` or `text.default`.
Its fill now reads `role.selected`, and its initials and icons read `role.text`.
This change applies to the web app, the desktop app and the admin console.

**Who is affected.** A deployment that states `background.avatar` or `text.default` is affected.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.
The account menu avatar no longer follows these values.
Other avatars still follow them until they move to the shared component.

**What to do.** To tune the avatar fill, state `role.selected`.
In `scheme_tokens`, `role.selected` takes a six-digit hex colour only, so a tuned fill is opaque.
To tune the initials, state `role.text` and give `text.secondary` the same colour.
`role.text` is the row of `text.secondary` on `legacy-roles.json`.
When `role.text` is not stated, a tuned `text.secondary` also sets `role.text`.
It also changes all text that reads `text.secondary`.
