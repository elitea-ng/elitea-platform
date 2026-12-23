# New skill versions keep package files; a missing skill icon is critical (#4389, #4392)

**Package files (#4389).** `POST /elitea_core/skill/prompt_lib/{project_id}/{skill_id}`
(create a version) with `instructions` in the body and no `source_version_id`
created a version with no package files. It now copies the package files, the
manifest hash, and (when the body omits them) the frontmatter and run settings
of the skill's `base` version, as a version created with `source_version_id`
already did. The copy comes from the version named by `source_version_id`, else from `base` (not from the skill's default version), and always stays inside the same skill and project. There is no switch to create a version without files: delete the files from the new version afterwards (`DELETE` on its file). `parent_version_id` stays empty in that case. A version that
already existed without files is not repaired: copy its files from another
version, or create it again.

**Icon (#4392).** A new version now also starts with the `meta.icon_meta` of
its source version (before, `meta` started empty).
`publish_skill_validate` and the inline gate of `publish_skill` now report a
version with no custom icon (`meta.icon_meta` absent or empty) as a critical
issue with `field: "icon"` ("No custom icon set", fix "Add a custom icon before
publishing"). The status is `FAIL`, `publish_skill_validate` answers 422 with no
`validation_token`, and `publish_skill` refuses with 400 and writes nothing.
This reverses the warning introduced for #3359. An API client that published
skills without an icon must bind one first
(`PUT /elitea_core/upload_skill_icon/prompt_lib/{project_id}/{version_id}`).

Versions that are already published stay published: only a new validation or publish is checked. A version whose icon was removed on purpose is not given the icon back by a new version made from it.

**Custom roles (administrators).** Publishing a skill now needs an icon, and setting an icon needs the four permissions `models.applications.skills.upload_icon.get`, `.post`, `.update` and `.delete`. The built-in `admin` and `editor` roles already hold them (shared migrations 0068 and 0102). A custom role that holds `models.applications.skills.publish` but not `models.applications.skills.upload_icon.update` can no longer publish a skill that has no icon: grant the icon permissions together with `skills.publish`. The publish dialog tells such a person that their role cannot set an icon and to ask a project administrator.
