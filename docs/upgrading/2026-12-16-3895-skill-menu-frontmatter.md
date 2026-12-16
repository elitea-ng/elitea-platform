# Skill rows carry `user_invocable` and `argument_hint` (#3895)

**What changed.** The chat skill menus (the `~` and `/skill` picker and
**+** > **Skills**) now hide a skill whose `SKILL.md` frontmatter says
`user-invocable: false`, and show its `argument-hint`. Before this change the
web and mobile apps never received either value, so every skill was listed and
no hint was shown.

**API (client contract 1.134, additive).** The `Skill` schema gains two
optional fields:

- `user_invocable` (boolean): false only when the frontmatter says
  `user-invocable: false` (or `user_invocable: false`). A missing key, or a
  value that is not a boolean, reads as true.
- `argument_hint` (string, at most 256 characters): the frontmatter's
  `argument-hint` (or `argument_hint`), on one line. Absent when there is none;
  a longer or non-string hint is left out.

They are set on `GET /elitea_core/skills/prompt_lib/{project_id}` rows (from
the base version), on the single-skill read (from the current version) and on
the `items` of `GET /elitea_core/application_skills/prompt_lib/{project_id}/{app_version_id}`
(from the version attached to the agent). The legacy `skills` half of that
response is unchanged.

**Who needs to act.**

- Nobody, to keep things working: no migration, no configuration, and no
  stored skill changes. The values are read from the frontmatter already
  stored with each skill version.
- API clients that build their own skill menu: treat an absent
  `user_invocable` as true (an older server never sends it), and hide a skill
  only when it is `false`.
- Skill authors: a skill that had `user-invocable: false` in its frontmatter
  disappears from the chat menus after the upgrade. The model can still load
  it. Remove the key, or set it to `true`, to list it again.

**Rollback.** Rolling back elitea-main stops sending both fields; the apps then
list every skill with no hint, as before.
