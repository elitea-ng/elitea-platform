---
date: 2026-12-16
---
## Chat skill menus follow `user-invocable` and `argument-hint`

The chat's skill menus now read two keys from a skill's `SKILL.md` frontmatter. A skill with `user-invocable: false` is no longer listed in the `~` and `/skill` picker or in **+** > **Skills**, so only the model invokes it; one already pinned to the conversation stays in **+** > **Skills** so you can switch it off. A skill's `argument-hint`, such as `[file] [focus]`, now shows beside its name, so you know what to write after `~name`. This works on the web, desktop and mobile apps. See [Skills](/menus/skills#skills-only-the-model-invokes-and-argument-hints).
