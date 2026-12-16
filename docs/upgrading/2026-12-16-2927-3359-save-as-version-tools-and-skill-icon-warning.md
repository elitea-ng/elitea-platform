# Save As Version with tools, and the skill icon publish warning (#2927, #3359)

**Save As Version with tools (#2927).** `POST /elitea_core/versions/prompt_lib/{project_id}/{application_id}`
with `copy_tools_from_version_id` answered 500 (`SQLSTATE 23502` on
`entity_tool_mapping.entity_id`) on every tenant that has run tenant migration
0125. The copy checked for the `entity_id` column with the quoted schema name,
never found it, and left the column out. It now copies `entity_id` with the
other columns. No migration and no configuration change. Agent versions that
failed to save before this change were rolled back whole, so there is nothing
to repair.

**Skill publish icon warning (#3359).** `publish_skill_validate` and the
inline gate of `publish_skill` now report a skill version with no custom icon
(`meta.icon_meta` absent or empty) as a warning with `field: "icon"`
("No custom icon set"). It is never a critical issue and never refuses a
publish. A skill that used to validate with `status: "PASS"` and has no icon
now validates with `status: "WARN"`, still with HTTP 200 and a
`validation_token`. The response shape is unchanged. A client that treats only
`PASS` as publishable should treat `WARN` the same way, as the web client
already does.
