# Agents: a published agent version keeps the skill text it was published with (#3714)

**What changed.** Publishing an agent version (and embedding its sub-agents)
now copies each attached skill version into a frozen, hidden skill version
(`skill_versions.status = 'embedded'`, named `frozen-<uuid>`) and pins the
published version's attachment to that copy. Before, the published version
pinned the author's editable skill version, so an edit of the skill changed
the published agent at once, without the publish checks or the skill trust
review seeing the new text. No migration: the status already existed as a
read-only skill version status.

**Who is affected.** API clients that read or write skill attachments and
skill versions:

- `skill_version_id` (and `version_name`) of a published or embedded agent
  version's skill attachment now names the frozen copy, not the version the
  draft pins. The draft keeps pinning the live version.
- The skill's version list does not include the frozen copies. Updating,
  deleting, restoring from, setting as default, setting an icon on, or
  attaching a frozen copy by its id is refused (409 for update and delete,
  404 for the others). A caller that reads the version before writing it,
  such as the internal skills tool, gets 404 for an update too.
- Publishing answers 422 `validation_failed` (rule `skill_content`) when the
  frozen skill text has placeholder text or a secret-shaped value, even with a
  validation token: the checks now judge the text the publish freezes.
- Unpublishing reverts the version to a draft and points its attachments back
  at the live skill versions; the frozen copies nothing pins any more are
  deleted. A new version made from a published one pins the live versions too.
  Deleting an agent now deletes its skill attachments, and the frozen copies.
- Exporting a published version ships the frozen copy it pins, marked
  `"frozen": true` in the skill's `versions` entry; frozen copies are never
  exported as skill history. Import and fork write every agent version as a
  draft, so they never create a frozen copy or a version named after one in
  the target project: the attachment resolves to the imported skill's `base`
  (the frozen text becomes `base` when the file carries no other version of
  that skill). The markdown export names such a skill's version `base`.

**What to do.** Nothing on upgrade. Versions published before the upgrade keep
pinning the live skill version until they are published again; to freeze the
text of an existing published version, unpublish it and publish it again.
