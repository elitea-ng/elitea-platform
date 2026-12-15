---
date: 2026-12-14
---
## Skills: the Instructions editor shows the SKILL.md header

**Name, Description and the header stay in step.** A skill's **Instructions** now open with the `---` / `name:` / `description:` / `---` block, as in the previous version. Editing **Name** or **Description** updates the block, and editing the block updates the fields. The instructions are still saved without the header, so the API and **Export** are unchanged. A header that is not valid YAML, is not closed, or has an empty or too long name shows its error and is not saved until you fix it. Pasting a whole `SKILL.md` still keeps the values you typed and offers the header's. See [Skills](/menus/skills#create-a-skill).
