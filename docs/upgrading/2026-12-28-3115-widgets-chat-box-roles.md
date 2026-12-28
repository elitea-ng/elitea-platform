# The greeting and the target button of a chat read colour roles (#3115, ADR-0062)

**What changed.** The greeting of an empty chat and the **To:** button above the message field read the colour roles in place of the previous ids.
The default pack colours stay the same in both schemes.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.text` | `text.secondary` | the line **Hello, …!** of an empty chat; the text of the **To:** button, which names the agent that answers |
| `role.textMuted` | `text.primary` | in an empty chat: the question **What can I do for you today?** and the welcome message of the agent |
| `role.border` | `border.lines` | the frame of the **To:** button |

The previous ids still paint the screens that read them. In a chat, the messages and the message field keep them.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on these screens. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
