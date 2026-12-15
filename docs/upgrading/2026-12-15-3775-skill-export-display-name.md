# Skills: SKILL.md export writes a slug name and `metadata.display_name` (#3775)

**What changed.** `GET .../skills/{id}/export` (and the version export) wrote the
skill's name as `name:` unchanged, so a skill whose name is not a valid Agent
Skills name (lowercase letters, digits, single hyphens, at most 64 characters,
no "claude" or "anthropic") produced a file import refused.

- Export writes a deterministic slug as `name:` when the name is not valid, and
  the original in `metadata.display_name`. A valid name is written unchanged and
  adds no `display_name`. A name with no letters or digits slugs to `skill`.
- Import (`.md`, `.zip`/`.skill`, and a SKILL.md header in Instructions) uses
  `metadata.display_name` as the skill's name when present (at most 128
  characters, trimmed); the header's `name` must still be a valid spec name.
  The key is reserved: it is not stored in the version's `metadata` frontmatter.

The API contract (`v2.yaml`) is unchanged; SKILL.md is file content. No migration.
