# Main: the Audit Trail filters and shows the work of an agent (#3818, ADR-0064)

**What changed.** The Audit Trail reads and the export take `via` (`mcp`,
`assistant` or `any_agent`; another value answers `400 audit.via_unknown`). Each row
answers `via`, `mcp_client`, `tool`, `plan_id`, `approval_id` and `critical_apply`,
null on a row no agent made. The page has the filter **Made by** and shows the fields
under the action. The client contract is 1.150 (additive).

**Needs your attention.**

- **The CSV export has six new columns, at the end of each line.** A script that reads
  columns by position still works. A script that refuses an unknown column needs a
  change.
- **No migration.** Rows written before the agent fields existed have none, so the
  filter does not find them.
