---
date: 2026-12-28
---
## AI instructions moved to the console

Service Prompts now have their own page in the management console: **Platform › AI instructions**. Each instruction has a name you know, shows where it is used and whether it was changed, and has **Reset to default**. An instruction keeps the placeholders of its built-in text. Instructions that no screen uses are not listed.

Changing them needs the new permission `platform.texts.manage`, on every route that can change them. Reading is unchanged. The Service Prompts and Environment rows are gone from the Settings menu, and their old addresses lead to the new page. The Environment values (sender name, error display time) had no effect in the web app and are no longer offered; stored values stay. Operators: see the upgrade note of 2026-12-28.
