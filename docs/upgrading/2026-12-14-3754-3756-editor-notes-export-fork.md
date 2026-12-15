# Agents: Editor notes in the exported agent file, and in the Fork dialog (#3754, #3756)

**What changed.** The markdown export (`.agent.md`, `elitea.agent/v1`) now writes
the version's Editor notes (`meta.notes`) as a top-level `notes` key, left out
when empty. The web import reads `notes` back into `meta.notes`. The JSON
export already carried the whole `meta`. The Fork parameters dialog shows the
notes read-only. No migration and no API contract change.

**Who is affected.** Tools that parse exported agent files: a file can now hold
a `notes` string key (at most 1000 characters). Readers that reject unknown keys
need to accept it. Files without it import as before.
