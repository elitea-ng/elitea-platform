# Account menu avatar uses shared colour roles (#3101, ADR-0062)

**What changed.** The account menu avatar no longer reads `background.avatar` or `text.default`.
Its initials and icons now use `role.selected` for fill and `role.text` for text and icons.
This change applies to the web app, desktop app, and admin console.

**Who is affected.** Deployments whose brand packs state `background.avatar` or `text.default` in `scheme_tokens` are affected.
The account menu avatar no longer follows these values.
Other raw avatars still follow these values until they move to the shared component.

**What to do.** State `role.selected` and `role.text` in `scheme_tokens` for each scheme that needs custom colours.
Alternatively, state `text.secondary`, which `role.text` follows through `legacy-roles.json` when no explicit `role.text` value exists.
These values affect all components that read these roles.
