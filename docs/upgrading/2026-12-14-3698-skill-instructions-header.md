# Skills: a SKILL.md header at the start of `instructions` is lifted out on save and on export (#3698, #3700)

**What changed.** Skill writes (create, update, and a new version) now look
for a SKILL.md YAML header at the very start of `instructions`. A leading
`---` block counts as a header only when it is a YAML mapping with a `name`
or `description` key; Markdown that merely opens with a `---` rule, or a
block that is not YAML, is stored as before.

When there is a header:

- `instructions` is stored without it (the body after the closing `---`).
- The request's own fields win. The header only fills what the request left
  empty: `name` and `description` (create and un-scoped update only; the
  value taken must pass the SKILL.md import name and description rules),
  `tags` when the request sends none (an explicit `[]` still clears), and
  `frontmatter_json` /
  `run_settings` keys the request does not set (`license`, `compatibility`,
  `allowed-tools`, `metadata`, other keys, and `metadata.elitea-*` run
  settings, read as SKILL.md import reads them). A new version never takes
  `name` or `description` from it: the skill's name is shared by its versions.
- A new version whose `instructions` are only a header (nothing after the
  closing `---`) is refused with 400; empty instructions would otherwise
  clone the source version.
- A header whose fields fail the SKILL.md import rules (for example a
  `license` that is not a string) is refused with 400, as import refuses it.
- An update without `frontmatter_json` (or `run_settings`) keeps every
  stored key of the version it writes: stored values win, and the header only
  adds keys the stored version does not have yet. An explicit
  `frontmatter_json` in the request still wins over the header key by key.

Export (`.md` and the `SKILL.md` in a package) no longer writes a second
header when stored instructions start with one: the stored header is dropped
from the body and its keys are merged into the export header, with the
skill's stored fields winning. Stored instructions that are only a header
are exported as they are, so the file still imports.

**Who is affected.** API clients that send a whole SKILL.md as
`instructions`: they now get the body stored and the header applied, instead
of the header saved as text. Nothing else changes; no migration. Skills saved
before this keep their stored text until they are next saved, and export
already handles them.
