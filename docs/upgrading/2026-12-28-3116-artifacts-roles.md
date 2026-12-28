# The Artifacts page reads colour roles (#3116, ADR-0062)

**What changed.** The **Artifacts** page reads the colour roles in place of the previous ids.
The default pack colours stay the same in light. In dark, a link of the path under the pointer is lighter, so that it is readable.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.text` | `text.secondary` | in the bucket panel: the names of the buckets, folders and files, the icon and the name of the storage, the names in the storage menu, the count and the size at the bottom; in the file table: the path above it, the labels of the header, the names and values of the rows, the page size and the range of rows |
| `role.border` | `border.lines` | the frame of the table header |
| `role.primaryText` | `primary.main` | a link of the path under the pointer. The role is the brand colour as text: it equals `role.primary` in light and is lighter in dark, where it is readable on the page |

The previous ids still paint the screens that read them. On the **Artifacts** page, the titles of the dialogs and of the
file preview keep `text.secondary`, which their styles read.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on this page. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
