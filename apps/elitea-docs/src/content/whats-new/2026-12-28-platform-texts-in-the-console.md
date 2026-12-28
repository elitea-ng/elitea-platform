---
date: 2026-12-28
---
## Platform texts moved to the console

The AI instructions (Service Prompts) and the display settings (Environment) now have their own page in the management console: **Platform › Platform texts**. Each instruction shows where it is used, whether it was changed, and has **Reset to default**. An instruction keeps the placeholders of its built-in text.

Changing them needs the new permission `platform.texts.manage`, on every route that can change them. Reading is unchanged. The two rows are gone from the Settings menu, and their old addresses lead to the new page. Operators: see the upgrade note of 2026-12-28.
