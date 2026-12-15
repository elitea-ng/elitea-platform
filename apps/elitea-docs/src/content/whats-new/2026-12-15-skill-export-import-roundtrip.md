---
date: 2026-12-15
---
## Skills with any name export and import back

**A skill exported as SKILL.md imports back under its own name.** A skill named `My Review Helper (v2)` used to export a file that **Import** refused, because the header's `name` must be a lowercase slug. **Export** now writes the slug (`my-review-helper-v2`) as `name` and your name in `metadata.display_name`, and **Import** restores it. Skills whose name is already a valid slug export exactly as before. See [Skills](/menus/skills#export-import-fork-and-publish).
