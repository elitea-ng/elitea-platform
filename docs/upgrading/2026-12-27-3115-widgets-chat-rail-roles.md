# The chat list of the sidebar reads colour roles (#3115, ADR-0062)

**What changed.** The chat list of the sidebar, on the web and on the desktop, reads the colour roles in place of the previous ids.
The default pack colours stay the same in both schemes.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.text` | `text.secondary` | the name of a chat, a folder and a place in the sidebar; the name of a folder, a task and a thread in **Local work** on the desktop; the captions **Chats** and **Local work** under the pointer; the name of a chat while you drag it |
| `role.primary` | `primary.main` | the border of the field that renames a chat or names a folder; the line around the folder or the recent chats that a dragged chat is over |
| `role.bg` | `background.default` | the fill of these name fields and of the field **Search chats** |

The previous ids still paint the screens that read them. In the chat list the quiet labels, the counts and the icons keep `text.metrics`. The border of the search field keeps `divider`. The fills of a selected row and of a row under the pointer keep their ids.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles in the chat list. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
