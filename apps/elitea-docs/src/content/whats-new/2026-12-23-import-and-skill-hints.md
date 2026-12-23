---
date: 2026-12-23
---

## Clearer skill import, skill hints in the message box, and a check of toolkit types on import

The **Import skill** dialog now shows the instructions of the skill before you import it, in a read-only block that you can scroll with the keyboard. When the server refuses a skill file, the alert now gives the reason, for example that a field must be true or false, and not a web address.

After you pick a skill with `~` or from **+** and **Skills**, the message box shows the skill's argument hint after its name until you type an argument. The hint is never sent.

An agent file with a toolkit of an unknown type no longer creates that toolkit. The import summary names the toolkit and its type, and the agent still imports without it.
- In a message with a mention, the text and the cursor stay together on every line, and the last lines of a long message are visible.
